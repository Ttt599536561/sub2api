//go:build unit

package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v85"
	"github.com/wechatpay-apiv3/wechatpay-go/core"
	"github.com/wechatpay-apiv3/wechatpay-go/core/auth"
	"github.com/wechatpay-apiv3/wechatpay-go/core/option"
)

type stripeRefundFailureBackend struct {
	stripeRefundBackend
	err error
}

func (b *stripeRefundFailureBackend) Call(string, string, string, stripe.ParamsContainer, stripe.LastResponseSetter) error {
	return b.err
}

func TestStripeRefundAmbiguousFailureKeepsHold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		pending bool
	}{
		{"timeout", context.DeadlineExceeded, true},
		{"server error", &stripe.Error{Type: stripe.ErrorTypeAPI, HTTPStatusCode: 500}, true},
		{"idempotency conflict", &stripe.Error{Type: stripe.ErrorTypeIdempotency, HTTPStatusCode: 400}, true},
		{"invalid request", &stripe.Error{Type: stripe.ErrorTypeInvalidRequest, HTTPStatusCode: 400}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &stripeRefundFailureBackend{err: tc.err}
			prov := &Stripe{initialized: true, config: map[string]string{"currency": "CNY"}, sc: stripe.NewClient("sk_test", stripe.WithBackends(&stripe.Backends{API: backend}))}
			resp, err := prov.Refund(context.Background(), payment.RefundRequest{OrderID: "order", TradeNo: "pi_1", Amount: "12.34"})
			require.Error(t, err)
			if !tc.pending {
				require.Nil(t, resp)
				return
			}
			require.NotNil(t, resp)
			require.Equal(t, payment.ProviderStatusPending, resp.Status)
			require.Empty(t, resp.RefundID)
			require.Equal(t, "re-order-1234", resp.RequestID)
		})
	}
}

func TestAirwallexRefundAmbiguousFailureKeepsHold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		pending bool
	}{
		{"upstream error", 502, "", true},
		{"missing refund identifier", 200, `{"status":"SETTLED"}`, true},
		{"truncated", 200, `{"id":`, true},
		{"invalid request", 400, `{"code":"invalid_argument"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/authentication/login":
					_, _ = io.WriteString(w, `{"token":"token-1","expires_at":"2099-01-01T00:00:00Z"}`)
				case "/api/v1/pa/refunds/create":
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					t.Errorf("unexpected request path %s", r.URL.Path)
				}
			}))
			defer server.Close()
			resp, err := mustTestAirwallexProvider(t, server).Refund(context.Background(), payment.RefundRequest{OrderID: "order", TradeNo: "int_1", Amount: "12.34"})
			require.Error(t, err)
			if !tc.pending {
				require.Nil(t, resp)
				return
			}
			require.NotNil(t, resp)
			require.Equal(t, payment.ProviderStatusPending, resp.Status)
			require.Empty(t, resp.RefundID)
			require.Equal(t, airwallexDeterministicRequestID("refund", "int_1", "12.34"), resp.RequestID)
		})
	}
}

type wxpayRefundSigner struct{}

func (wxpayRefundSigner) Sign(context.Context, string) (*auth.SignatureResult, error) {
	return &auth.SignatureResult{MchID: "merchant", CertificateSerialNo: "serial", Signature: "test"}, nil
}
func (wxpayRefundSigner) Algorithm() string { return "test" }

type wxpayRefundTransport struct {
	status int
	body   string
}

func (tr wxpayRefundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := tr.status, tr.body
	if req.Method == http.MethodGet {
		status, body = 200, `{"amount":{"total":1234}}`
	} else if status == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestWxpayRefundAmbiguousFailureKeepsHold(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport wxpayRefundTransport
		pending   bool
	}{
		{"connection lost", wxpayRefundTransport{}, true},
		{"internal error", wxpayRefundTransport{500, `{"code":"SYSTEM_ERROR"}`}, true},
		{"invalid request", wxpayRefundTransport{400, `{"code":"PARAM_ERROR"}`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client, err := core.NewClient(ctx, option.WithSigner(wxpayRefundSigner{}), option.WithoutValidator(), option.WithHTTPClient(&http.Client{Transport: tc.transport}))
			require.NoError(t, err)
			prov := &Wxpay{coreClient: client, config: map[string]string{"mchId": "merchant"}}
			resp, err := prov.Refund(ctx, payment.RefundRequest{OrderID: "order", TradeNo: "trade", Amount: "12.34"})
			require.ErrorContains(t, err, "wxpay refund:")
			if !tc.pending {
				require.Nil(t, resp)
				return
			}
			require.NotNil(t, resp)
			require.Equal(t, payment.ProviderStatusPending, resp.Status)
			require.Equal(t, "order-refund-1234", resp.RefundID)
		})
	}
}

func TestEasyPayRefundUntrustedReplyDoesNotTriggerFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"bad gateway", 502, "order not found"},
		{"malformed", 200, "order not found"},
		{"missing code", 200, `{"msg":"order not found"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.FormValue("out_trade_no") != "order" {
					t.Errorf("retried with another identifier after an ambiguous result")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			resp, err := newTestEasyPay(t, server.URL).Refund(context.Background(), payment.RefundRequest{OrderID: "order", TradeNo: "trade", Amount: "12.34"})
			require.Error(t, err)
			require.NotNil(t, resp)
			require.Equal(t, payment.ProviderStatusPending, resp.Status)
			require.Equal(t, "order", resp.RefundID)
		})
	}
}

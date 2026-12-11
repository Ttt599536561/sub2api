//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestRefundRechecksFullBalanceAfterPreparation(t *testing.T) {
	for _, initial := range []string{OrderStatusCompleted, OrderStatusRefundRequested, OrderStatusRefundFailed} {
		t.Run(initial, func(t *testing.T) {
			ctx := context.Background()
			client := newPaymentConfigServiceTestClient(t)
			order := createCompletedRefundableOrderForTest(t, ctx, client, "concurrent-spend")
			client.PaymentOrder.UpdateOneID(order.ID).SetStatus(initial).ExecX(ctx)
			client.User.UpdateOneID(order.UserID).SetBalance(100).ExecX(ctx)
			prov := &successRefundProviderTestDouble{}
			t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
			svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: &postMergeRefundUserRepository{client: client}}
			plan, early, err := svc.PrepareRefund(ctx, order.ID, 100, "refund", false, true)
			require.NoError(t, err)
			require.Nil(t, early)
			client.User.UpdateOneID(order.UserID).AddBalance(-75).ExecX(ctx)
			result, err := svc.ExecuteRefund(ctx, plan)
			require.NoError(t, err)
			require.Zero(t, prov.refundCalls, "a normal refund cannot spend less than the planned amount")
			require.True(t, result.RequireForce)
			require.False(t, result.Success)
			require.Equal(t, 25.0, client.User.GetX(ctx, order.UserID).Balance)
			require.Equal(t, initial, client.PaymentOrder.GetX(ctx, order.ID).Status)

			plan, early, err = svc.PrepareRefund(ctx, order.ID, 100, "force", true, true)
			require.NoError(t, err)
			require.Nil(t, early)
			result, err = svc.ExecuteRefund(ctx, plan)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, 25.0, result.BalanceDeducted)
			require.Zero(t, client.User.GetX(ctx, order.UserID).Balance)
			require.Equal(t, 1, prov.refundCalls)
		})
	}
}

func TestRefundMissingStripePaymentIntentCannotReportSuccess(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "missing-intent")
	client.PaymentOrder.UpdateOneID(order.ID).SetPaymentTradeNo("").ExecX(ctx)
	client.User.UpdateOneID(order.UserID).SetBalance(100).ExecX(ctx)
	prov := &successRefundProviderTestDouble{}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: &postMergeRefundUserRepository{client: client}}
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 100, "refund", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	result, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Zero(t, prov.refundCalls)
	require.Equal(t, 100.0, client.User.GetX(ctx, order.UserID).Balance)
	require.Equal(t, OrderStatusCompleted, client.PaymentOrder.GetX(ctx, order.ID).Status)
	require.Zero(t, countRefundAuditsForTest(t, ctx, client, order.ID, "REFUND_SUCCESS"))
}

type refundLostIDProvider struct{ postMergePendingRefundProvider }

func (p *refundLostIDProvider) Refund(_ context.Context, req payment.RefundRequest) (*payment.RefundResponse, error) {
	p.refundAmounts = append(p.refundAmounts, req.Amount)
	return &payment.RefundResponse{RequestID: "original-idempotency-key", Status: payment.ProviderStatusPending}, context.DeadlineExceeded
}

func TestRefundUnknownGatewayIdentifierCannotFinalizeAnotherRefund(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	order := createCompletedRefundableOrderForTest(t, ctx, client, "lost-refund-id")
	client.User.UpdateOneID(order.UserID).SetBalance(100).ExecX(ctx)
	prov := &refundLostIDProvider{}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	svc := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: &postMergeRefundUserRepository{client: client}}
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 100, "refund", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	result, err := svc.ExecuteRefund(ctx, plan)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Warning, "verify")
	detail, err := svc.latestRefundPendingDetail(ctx, order.ID)
	require.NoError(t, err)
	require.Equal(t, "original-idempotency-key", detail.GatewayRequestID)
	require.Empty(t, detail.RefundID)
	_, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.Equal(t, "REFUND_MANUAL_VERIFICATION_REQUIRED", infraerrors.Reason(err))
	require.Zero(t, prov.queryCalls)
	require.Equal(t, []string{"100.00"}, prov.refundAmounts)
	require.Equal(t, OrderStatusRefundPending, client.PaymentOrder.GetX(ctx, order.ID).Status)
	require.Zero(t, client.User.GetX(ctx, order.UserID).Balance)
}

func TestRefundEasyPayRequiresGatewayConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		tradeNo      string
		loseResponse bool
	}{
		{name: "redirect without upstream trade number"},
		{name: "response lost", tradeNo: "trade_refund", loseResponse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := newPaymentConfigServiceTestClient(t)
			order := createCompletedRefundableOrderForTest(t, ctx, client, "easy-refund")
			instanceID, err := strconv.ParseInt(*order.ProviderInstanceID, 10, 64)
			require.NoError(t, err)
			client.PaymentProviderInstance.UpdateOneID(instanceID).SetProviderKey(payment.TypeEasyPay).SetSupportedTypes("wxpay").ExecX(ctx)
			client.PaymentOrder.UpdateOneID(order.ID).SetPaymentType(payment.TypeWxpay).SetPaymentTradeNo(tc.tradeNo).ExecX(ctx)
			client.User.UpdateOneID(order.UserID).SetBalance(100).ExecX(ctx)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Query().Get("act") != "refund" || r.FormValue("out_trade_no") != order.OutTradeNo {
					t.Errorf("unexpected refund request")
				}
				if tc.loseResponse {
					panic(http.ErrAbortHandler)
				}
				_, _ = w.Write([]byte(`{"code":1}`))
			}))
			defer server.Close()
			svc := &PaymentService{
				entClient: client, userRepo: &postMergeRefundUserRepository{client: client},
				loadBalancer: &easyPayRefundLoadBalancer{config: map[string]string{
					"pid": "1001", "pkey": "test-key", "apiBase": server.URL,
					"notifyUrl": "https://site.example/notify", "returnUrl": "https://site.example/return",
				}},
			}
			plan, early, err := svc.PrepareRefund(ctx, order.ID, 100, "refund", false, true)
			require.NoError(t, err)
			require.Nil(t, early)
			result, err := svc.ExecuteRefund(ctx, plan)
			require.NoError(t, err)
			require.Equal(t, int32(1), calls.Load())
			require.Zero(t, client.User.GetX(ctx, order.UserID).Balance)
			if !tc.loseResponse {
				require.True(t, result.Success)
				require.Equal(t, OrderStatusRefunded, client.PaymentOrder.GetX(ctx, order.ID).Status)
				return
			}
			require.False(t, result.Success)
			require.Equal(t, OrderStatusRefundPending, client.PaymentOrder.GetX(ctx, order.ID).Status)
			detail, err := svc.latestRefundPendingDetail(ctx, order.ID)
			require.NoError(t, err)
			require.True(t, detail.DeductionHeld)
			require.Equal(t, order.OutTradeNo, detail.RefundID)
			retry, early, err := svc.PrepareRefund(ctx, order.ID, 20, "retry", true, false)
			require.NoError(t, err)
			require.Nil(t, early)
			_, err = svc.ExecuteRefund(ctx, retry)
			require.Equal(t, "REFUND_QUERY_UNSUPPORTED", infraerrors.Reason(err))
			require.Equal(t, int32(1), calls.Load())
			require.Zero(t, client.User.GetX(ctx, order.UserID).Balance)
		})
	}
}

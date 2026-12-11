package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

var errPrepareResponsesCachePolicy = errors.New("prepare Responses group cache policy")

// Keep a view of the serialized payload until dispatch. The image and Lite
// bridges can still replace the endpoint or body after this request is built.
type responsesHTTPBody struct {
	*bytes.Reader
	data []byte
}

func (responsesHTTPBody) Close() error { return nil }

func newResponsesHTTPPost(ctx context.Context, targetURL string, data []byte) (*http.Request, error) {
	reader := bytes.NewReader(data)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, reader)
	if err == nil && len(data) != 0 {
		req.Body = responsesHTTPBody{reader, data}
	}
	return req, err
}

// Check the actual upstream endpoint, including Grok and custom base URLs.
func applyResponsesHTTPPromptCachePolicy(req *http.Request) error {
	if req.Method != http.MethodPost || !strings.HasSuffix(strings.TrimRight(req.URL.Path, "/"), "/responses") ||
		req.Context().Value(responsesPromptCachePolicyContextKey{}) == nil {
		return nil
	}
	if req.Body == nil {
		return fmt.Errorf("missing Responses generation body")
	}
	final, ok := req.Body.(responsesHTTPBody)
	if !ok {
		// A later compatibility step replaced the original payload.
		data, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return fmt.Errorf("read final Responses generation body: %w", err)
		}
		final.data = data
	}
	body, err := applyResponsesPromptCachePolicy(req.Context(), final.data)
	if err != nil {
		return err
	}
	if ok && bytes.Equal(final.data, body) {
		return nil
	}
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Del("Content-Length")
	return nil
}

package modelhttp

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levmv/skot/model"
)

func TestDecodeProviderErrorFallbacks(t *testing.T) {
	tests := []struct {
		name, body, want, notWant string
	}{
		{name: "empty structured message", body: `{"error":{"message":"","type":"request_error"}}`, want: "): Bad Request", notWant: `{"error":`},
		{name: "plain body", body: "upstream proxy failed", want: "upstream proxy failed"},
		{name: "status text", want: "): " + http.StatusText(http.StatusBadRequest)},
		{name: "unknown metadata shape", body: `{"error":{"message":"opaque detail","type":"request_error","metadata":["gateway detail"]}}`, want: "opaque detail", notWant: `{"error":`},
		{name: "unknown metadata field shape", body: `{"error":{"message":"opaque detail","type":"request_error","metadata":{"error_type":{"nested":true}}}}`, want: "opaque detail", notWant: `{"error":`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := &http.Response{
				Status: "400 Bad Request", StatusCode: http.StatusBadRequest,
				Header: http.Header{}, Body: io.NopCloser(strings.NewReader(test.body)),
			}
			err := DecodeProviderError("provider", "model", response, []byte(test.body), nil)
			if !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %q, want %q", err, test.want)
			}
			if test.notWant != "" && strings.Contains(err.Error(), test.notWant) {
				t.Fatalf("error = %q, do not want %q", err, test.notWant)
			}
		})
	}
}

func TestNewProviderErrorClassifiesCallerActionWithoutParsingMessage(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		wantKind  model.ProviderErrorKind
		wantText  string
		retryable bool
	}{
		{name: "invalid credential", status: http.StatusUnauthorized, wantKind: model.ProviderErrorAuthentication, wantText: "rejected the credential"},
		{name: "quota exhausted", status: http.StatusPaymentRequired, wantKind: model.ProviderErrorQuota, wantText: "quota is exhausted"},
		{name: "access denied", status: http.StatusForbidden, wantKind: model.ProviderErrorPermission, wantText: "denied access"},
		{name: "temporary rate limit", status: http.StatusTooManyRequests, wantKind: model.ProviderErrorRateLimit, wantText: "temporarily rate limited", retryable: true},
		{name: "bad request", status: http.StatusBadRequest, wantKind: model.ProviderErrorRequest, wantText: "rejected the request"},
		{name: "request too large", status: http.StatusRequestEntityTooLarge, wantKind: model.ProviderErrorRequestTooLarge, wantText: "rejected the oversized request"},
		{name: "service failure", status: http.StatusBadGateway, wantKind: model.ProviderErrorUnavailable, wantText: "temporarily unavailable", retryable: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := NewProviderError(ProviderErrorDetails{
				Provider: "opencode-go", Model: "candidate", StatusCode: test.status,
				Status: http.StatusText(test.status), Message: "opaque upstream prose",
				Code: "ROUTE_CODE", RetryAfter: 3 * time.Second,
			})
			var providerErr *model.ProviderError
			if !errors.Is(err, model.ErrProviderFailure) || !errors.As(err, &providerErr) {
				t.Fatalf("error = %v", err)
			}
			if got := errors.Is(err, model.ErrModelRequestTooLarge); got != (test.wantKind == model.ProviderErrorRequestTooLarge) {
				t.Fatalf("request-too-large classification = %v", got)
			}
			if providerErr.Kind != test.wantKind || providerErr.Code != "route_code" || providerErr.Type != "" ||
				providerErr.Retryable != test.retryable || providerErr.RetryAfter != 3*time.Second {
				t.Fatalf("metadata = %#v", providerErr)
			}
			if !strings.Contains(err.Error(), test.wantText) || !strings.Contains(err.Error(), "opaque upstream prose") {
				t.Fatalf("text = %q", err)
			}
		})
	}
}

func TestStructuredContextLimitSignalsClassifyOversizedRequests(t *testing.T) {
	for _, test := range []struct {
		name, code, errorType string
	}{
		{name: "request too large code", code: "REQUEST_TOO_LARGE"},
		{name: "request too large type", errorType: "request_too_large"},
		{name: "context length code", code: "context_length_exceeded"},
		{name: "context length type", errorType: "CONTEXT_LENGTH_EXCEEDED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := NewProviderError(ProviderErrorDetails{
				Provider: "compatible", Model: "model", StatusCode: http.StatusBadRequest,
				Code: test.code, Type: test.errorType, Message: "opaque provider detail",
			})
			var providerErr *model.ProviderError
			if !errors.Is(err, model.ErrModelRequestTooLarge) || !errors.As(err, &providerErr) ||
				providerErr.Kind != model.ProviderErrorRequestTooLarge || providerErr.Retryable {
				t.Fatalf("error/metadata = %v / %#v", err, providerErr)
			}
		})
	}
}

func TestStatuslessInvalidRequestSignalIsNonRetryable(t *testing.T) {
	for _, details := range []ProviderErrorDetails{
		{Code: "INVALID_REQUEST_ERROR"},
		{Type: "invalid_request_error"},
	} {
		details.Provider = "compatible"
		details.Model = "model"
		details.Message = "opaque provider detail"
		err := NewProviderError(details)
		var providerErr *model.ProviderError
		if !errors.As(err, &providerErr) || providerErr.Kind != model.ProviderErrorRequest || providerErr.Retryable {
			t.Fatalf("error/metadata = %v / %#v", err, providerErr)
		}
	}
}

func TestAnthropicGenericBadRequestDoesNotGuessContextOverflow(t *testing.T) {
	err := NewProviderError(ProviderErrorDetails{
		Provider: "anthropic", StatusCode: http.StatusBadRequest,
		Type: "invalid_request_error", Message: "provider prose says the prompt is too long",
	})
	var providerErr *model.ProviderError
	if errors.Is(err, model.ErrModelRequestTooLarge) || !errors.As(err, &providerErr) ||
		providerErr.Kind != model.ProviderErrorRequest {
		t.Fatalf("error/metadata = %v / %#v", err, providerErr)
	}
}

func TestDecodeProviderErrorUsesMetadataErrorType(t *testing.T) {
	response := &http.Response{
		Status: "400 Bad Request", StatusCode: http.StatusBadRequest, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(`{"error":{"message":"opaque detail","type":"invalid_request_error","code":"invalid_prompt","metadata":{"error_type":"context_length_exceeded"}}}`)),
	}
	body, _ := io.ReadAll(response.Body)
	err := DecodeProviderError("openrouter", "model", response, body, nil)
	var providerErr *model.ProviderError
	if !errors.Is(err, model.ErrModelRequestTooLarge) || !errors.As(err, &providerErr) ||
		providerErr.Kind != model.ProviderErrorRequestTooLarge || providerErr.Code != "invalid_prompt" ||
		providerErr.Type != "context_length_exceeded" {
		t.Fatalf("error/metadata = %v / %#v", err, providerErr)
	}
}

func TestErrorCodeAcceptsOnlyScalarWireCodes(t *testing.T) {
	if got := ErrorCode(" quota_exhausted "); got != "quota_exhausted" {
		t.Fatalf("string code = %q", got)
	}
	if got := ErrorCode(float64(42)); got != "42" {
		t.Fatalf("numeric code = %q", got)
	}
	if got := ErrorCode(map[string]any{"nested": true}); got != "" {
		t.Fatalf("composite code = %q", got)
	}
}

func TestStructuredLimitSignalsOverrideGenericRequestType(t *testing.T) {
	for _, test := range []struct {
		name, code, errorType string
		status                int
		kind                  model.ProviderErrorKind
		retryable             bool
	}{
		{name: "quota code", status: 429, code: "insufficient_quota", errorType: "invalid_request_error", kind: model.ProviderErrorQuota},
		{name: "quota type", status: 429, errorType: "INSUFFICIENT_QUOTA", kind: model.ProviderErrorQuota},
		{name: "usage limit", status: 429, code: "USAGE_LIMIT_REACHED", errorType: "invalid_request_error", kind: model.ProviderErrorQuota},
		{name: "spend limit on 429", status: 429, code: "spend_limit_reached", errorType: "rate_limit_error", kind: model.ProviderErrorQuota},
		{name: "api key spend limit on 429", status: 429, code: "api_key_spend_limit_exceeded", errorType: "rate_limit_error", kind: model.ProviderErrorQuota},
		{name: "stream budget reached", code: "budget_reached", kind: model.ProviderErrorQuota},
		{name: "stream billing error", errorType: "billing_error", kind: model.ProviderErrorQuota},
		{name: "stream model not found", code: "model_not_found", kind: model.ProviderErrorRequest},
		{name: "stream content policy", code: "content_policy_violation", kind: model.ProviderErrorRequest},
		{name: "stream auth error", errorType: "authentication_error", kind: model.ProviderErrorAuthentication},
		{name: "stream permission error", errorType: "permission_error", kind: model.ProviderErrorPermission},
		{name: "stream overloaded", errorType: "overloaded_error", kind: model.ProviderErrorUnavailable, retryable: true},
		{name: "stream subscription", code: "usage_not_included", errorType: "invalid_request_error", kind: model.ProviderErrorSubscription},
		{name: "stream rate limit", code: "rate_limit_exceeded", errorType: "invalid_request_error", kind: model.ProviderErrorRateLimit, retryable: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := NewProviderError(ProviderErrorDetails{
				Provider: "compatible", Model: "model", StatusCode: test.status,
				Code: test.code, Type: test.errorType, Message: "opaque provider detail",
			})
			var providerErr *model.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Kind != test.kind || providerErr.Retryable != test.retryable ||
				providerErr.Code != strings.ToLower(test.code) || providerErr.Type != strings.ToLower(test.errorType) {
				t.Fatalf("metadata = %#v", providerErr)
			}
		})
	}
}

func TestDeepSeekUnknownHTTP429SignalRemainsRetryableRateLimit(t *testing.T) {
	err := NewProviderError(ProviderErrorDetails{
		Provider: "deepseek", Model: "deepseek-v4-flash", StatusCode: http.StatusTooManyRequests,
		Code: "requests_too_fast", Type: "rate_limit_error", Message: "opaque provider detail",
	})
	var providerErr *model.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != model.ProviderErrorRateLimit || !providerErr.Retryable {
		t.Fatalf("metadata = %#v", providerErr)
	}
}

func TestDecodeProviderErrorUsesGoogleStatusFallback(t *testing.T) {
	body := `{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"4s"}]}}`
	response := &http.Response{
		Status: "429 Too Many Requests", StatusCode: http.StatusTooManyRequests,
		Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)),
	}
	err := DecodeProviderError("google", "gemini", response, []byte(body), nil)
	if err.Kind != model.ProviderErrorRateLimit || !err.Retryable || err.Code != "429" || err.Type != "resource_exhausted" || err.RetryAfter != 4*time.Second {
		t.Fatalf("google error = %#v", err)
	}

	numericStatusBody := `{"error":{"message":"bad","status":400}}`
	badReq := &http.Response{
		Status: "400 Bad Request", StatusCode: http.StatusBadRequest,
		Header: http.Header{}, Body: io.NopCloser(strings.NewReader(numericStatusBody)),
	}
	err = DecodeProviderError("gateway", "model", badReq, []byte(numericStatusBody), nil)
	if err.Kind != model.ProviderErrorRequest || err.Type != "" || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("numeric status error = %#v", err)
	}
}

func TestDecodeProviderErrorHandlesDetailsCodeAndShouldRetryHeader(t *testing.T) {
	body := `{"type":"error","error":{"type":"rate_limit_error","message":"spend cap reached","details":{"error_code":"enforced_spend_limit_reached"}}}`
	response := &http.Response{
		Status: "429 Too Many Requests", StatusCode: http.StatusTooManyRequests,
		Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)),
	}
	if err := DecodeProviderError("anthropic", "claude", response, []byte(body), nil); err.Kind != model.ProviderErrorQuota || err.Retryable || err.Code != "enforced_spend_limit_reached" {
		t.Fatalf("HTTP details.error_code = %#v", err)
	}

	inBand := NewProviderEnvelopeError("anthropic", "claude", "", &ProviderErrorEnvelope{
		Type: "rate_limit_error", Message: "spend cap reached", Details: []byte(`{"error_code":"enforced_spend_limit_reached"}`),
	})
	var providerErr *model.ProviderError
	if !errors.As(inBand, &providerErr) || providerErr.Kind != model.ProviderErrorQuota || providerErr.Retryable || providerErr.Code != "enforced_spend_limit_reached" {
		t.Fatalf("in-band details.error_code = %#v", providerErr)
	}

	for _, status := range []int{http.StatusInternalServerError, http.StatusTooManyRequests} {
		errBody := `{"error":{"type":"api_error","message":"do not retry"}}`
		resp := &http.Response{
			Status: http.StatusText(status), StatusCode: status,
			Header: http.Header{"X-Should-Retry": {" false "}},
			Body:   io.NopCloser(strings.NewReader(errBody)),
		}
		if err := DecodeProviderError("anthropic", "claude", resp, []byte(errBody), nil); err.Retryable {
			t.Fatalf("status %d with x-should-retry: false stayed retryable: %#v", status, err)
		}
	}
}

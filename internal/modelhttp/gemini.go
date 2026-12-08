package modelhttp

import (
	"encoding/json/jsontext"
	"fmt"
	"strconv"
	"time"

	"github.com/levmv/skot/model"
)

// GeminiResponseFields are shared by text and image GenerateContent responses.
// Candidate content and finish reasons are interpreted by the caller.
type GeminiResponseFields struct {
	Usage          jsontext.Value `json:"usageMetadata"`
	ResponseID     string         `json:"responseId"`
	ModelVersion   string         `json:"modelVersion"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Error *ProviderErrorEnvelope `json:"error"`
}

func (f GeminiResponseFields) ObserveUsage(usage *UsageAccumulator, profile model.ResponseProfile, final bool) error {
	if f.ResponseID != "" {
		usage.Snapshot.ResponseID = f.ResponseID
	}
	if f.ModelVersion != "" {
		usage.Snapshot.Model = f.ModelVersion
	}
	return usage.Observe(f.Usage, "gemini", profile, final)
}

func (f GeminiResponseFields) ProviderError(provider, apiModel string, retryAfter time.Duration) error {
	if f.Error == nil {
		return nil
	}
	code := ErrorCode(f.Error.Code)
	status, _ := strconv.Atoi(code)
	if code == "0" {
		code = ""
	}
	return NewProviderError(ProviderErrorDetails{
		Provider: provider, Model: apiModel, InBandStatusCode: status, Code: code,
		Message: f.Error.Message, Type: f.Error.errorType(),
		RetryAfter: max(retryAfter, GoogleRetryDelay(f.Error.Details)),
	})
}

// GeminiFinishReason maps a terminal GenerateContent reason to a stop reason or
// a classified upstream failure. A stop reason does not imply a complete image.
func GeminiFinishReason(provider, value string) (string, error) {
	switch value {
	case "STOP":
		return "stop", nil
	case "MAX_TOKENS":
		return "max_tokens", nil
	case "CONTINUATION":
		// Returning partial output does not automatically spend another request
		// to follow the provider's continuation token.
		return "incomplete", nil
	case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION", "ESCALATION":
		return "content_filter", nil
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "MALFORMED_RESPONSE":
		// Generation failed; a fresh attempt can succeed with the same input.
		return "", &model.ProviderError{Cause: model.MarkProviderFailure(fmt.Errorf("%s generation failed: %s", provider, value)), Code: value, Retryable: true}
	case "MISSING_THOUGHT_SIGNATURE":
		return "", &model.ProviderError{Cause: model.MarkProviderFailure(fmt.Errorf("%s rejected history with a missing thought signature", provider)), Code: value, Kind: model.ProviderErrorRequest}
	case "PUP_LIMITED_DISABLED":
		return "", &model.ProviderError{Cause: model.MarkProviderFailure(fmt.Errorf("%s account is limited or disabled", provider)), Code: value, Kind: model.ProviderErrorPermission}
	case "OTHER", "IMAGE_OTHER", "NO_IMAGE", "TOO_MANY_TOOL_CALLS":
		return "", &model.ProviderError{Cause: model.MarkProviderFailure(fmt.Errorf("%s generation failed: %s", provider, value)), Code: value}
	default:
		return "", UnsupportedCompletionReasonError(provider, value)
	}
}

package modelconfig

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/levmv/skot/internal/access"
	productlimits "github.com/levmv/skot/internal/limits"
	"github.com/levmv/skot/internal/modelhttp"
	"github.com/levmv/skot/model"
	"github.com/levmv/skot/model/anthropic"
	"github.com/levmv/skot/model/chatcompletions"
	"github.com/levmv/skot/model/google"
	responsemodel "github.com/levmv/skot/model/responses"
	"github.com/levmv/skot/model/transport"
)

type BackendOptions struct {
	External          access.Lookup
	RequireCredential bool
	UseEnvironment    bool
	HTTPClient        *http.Client
	Masker            interface{ Add(string) }
	APIKey            string
}

func Info(route Route) (model.Info, error) {
	var backendID string
	switch route.API {
	case ChatCompletions:
		backendID = chatcompletions.BackendID(route.Provider)
	case Responses:
		backendID = responsemodel.BackendID(route.Provider)
	case AnthropicMessages:
		backendID = anthropic.BackendID(route.Provider)
	case Gemini:
		backendID = google.BackendID(route.Provider)
	default:
		return model.Info{}, fmt.Errorf("unsupported model API %q", route.API)
	}
	return model.Info{
		BackendID: backendID, Provider: route.Provider, Model: route.Model,
		ReasoningEffort: route.ReasoningEffort, ProviderStateContract: route.ProviderStateContract,
		ImageInputUnsupported: route.ImageInputUnsupported,
		ContextWindow:         route.ContextWindow, ContextWindowEstimated: route.ContextWindowEstimated,
		CompactionThreshold: route.CompactionThreshold,
		MaxRequestBytes:     productlimits.MaxModelRequestBytes, MaxCompletionBytes: productlimits.MaxModelCompletionBytes,
		Endpoint: modelhttp.PublicEndpoint(route.BaseURL),
	}, nil
}

func BuildBackend(ctx context.Context, route Route, credentials CredentialStore, options BackendOptions) (model.Backend, *transport.Connection, error) {
	options.APIKey = strings.TrimSpace(options.APIKey)
	if route.Provider == "openai-codex" && options.APIKey != "" {
		return nil, nil, model.MarkInvalidRequest(errors.New("openai-codex requires OAuth credentials, not an API key"))
	}
	if !KnownAPI(route.API) {
		return nil, nil, model.MarkInvalidRequest(fmt.Errorf("unsupported model API %q", route.API))
	}
	bearer := BearerAuthorizer{
		Provider: route.Provider, ModelURI: route.URI,
		External: options.External, Store: credentials, APIKey: options.APIKey,
		AllowMissing:   route.CustomEndpoint && !route.CredentialRequired || route.Credentialless,
		UseEnvironment: options.UseEnvironment, Environment: route.CredentialEnvironment,
	}
	var authorizer transport.Authorizer = bearer
	if route.Provider == "openai-codex" {
		if route.CustomEndpoint || route.API != Responses {
			return nil, nil, model.MarkInvalidRequest(errors.New("openai-codex requires the ChatGPT Codex endpoint and Responses API"))
		}
		authorizer = CodexAuthorizer{External: options.External, Store: credentials, ModelURI: route.URI, Client: options.HTTPClient, Masker: options.Masker}
		options.HTTPClient = CodexHTTPClient(options.HTTPClient)
	}
	switch route.API {
	case AnthropicMessages:
		authorizer = APIKeyAuthorizer(bearer)
	case Gemini:
		authorizer = GoogleAuthorizer(bearer)
	}
	if route.AuthNone && options.APIKey == "" {
		authorizer = nil
	}
	backend, connection, err := BuildConfiguredBackend(route, options.HTTPClient, authorizer)
	if err != nil {
		return nil, nil, err
	}
	// Validate the entire route before asking an external owner for access.
	if options.RequireCredential && authorizer != nil && !bearer.AllowMissing {
		if _, err := bearer.token(ctx); err != nil {
			return nil, nil, err
		}
	}
	return backend, connection, nil
}

// BuildConfiguredBackend assembles a fully specified route without consulting
// the catalog, credentials, or environment. Both public construction paths and
// the application use this assembly after choosing their configuration.
func BuildConfiguredBackend(route Route, client *http.Client, authorizer transport.Authorizer) (model.Backend, *transport.Connection, error) {
	apiModel := route.APIModel
	if apiModel == "" {
		apiModel = route.Model
	}
	path := "/chat/completions"
	switch route.API {
	case Responses:
		path = "/responses"
	case AnthropicMessages:
		path = "/messages"
	case Gemini:
		path = "/models/" + url.PathEscape(apiModel) + ":streamGenerateContent?alt=sse"
	}
	connection, err := transport.New(transport.Config{
		API: string(route.API), Provider: route.Provider, APIModel: apiModel,
		Endpoint:   strings.TrimRight(strings.TrimSpace(route.BaseURL), "/") + path,
		HTTPClient: client, Authorizer: authorizer, Header: route.Header,
		ResponseProfile: route.ResponseProfile, RequestEncoding: route.RequestEncoding,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("initialize connection: %w", err)
	}
	var backend model.Backend
	switch route.API {
	case ChatCompletions:
		backend, err = chatcompletions.New(chatcompletions.Config{
			MaxOutputTokens:       route.MaxOutputTokens,
			ImageInputUnsupported: route.ImageInputUnsupported,
			Connection:            connection,
			ReasoningEffort:       route.ReasoningEffort, Traits: route.ChatTraits,
		})
	case Responses:
		backend, err = responsemodel.New(responsemodel.Config{
			MaxOutputTokens:       route.MaxOutputTokens,
			ImageInputUnsupported: route.ImageInputUnsupported,
			Connection:            connection,
			ReasoningEffort:       route.ReasoningEffort, Traits: route.ResponsesTraits,
		})
	case AnthropicMessages:
		backend, err = anthropic.New(anthropic.Config{
			ImageInputUnsupported:  route.ImageInputUnsupported,
			Connection:             connection,
			ReasoningEffort:        route.ReasoningEffort,
			MaxTokens:              route.MaxOutputTokens,
			DropMismatchedThinking: route.DropMismatchedThinking,
		})
	case Gemini:
		backend, err = google.New(google.Config{
			MaxOutputTokens: route.MaxOutputTokens,
			Connection:      connection, ReasoningEffort: route.ReasoningEffort,
			ImageInputUnsupported: route.ImageInputUnsupported,
		})
	default:
		return nil, nil, model.MarkInvalidRequest(fmt.Errorf("unsupported model API %q", route.API))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("initialize model: %w", err)
	}
	return backend, connection, nil
}

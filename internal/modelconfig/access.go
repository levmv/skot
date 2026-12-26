package modelconfig

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/levmv/skot/internal/access"
	"github.com/levmv/skot/internal/codexauth"
	"github.com/levmv/skot/internal/state"
)

// Access is the private representation of provider.Access. Keep the protocol
// independent of stored credential profiles, especially OAuth refresh tokens.
type Access struct {
	message accessMessage
	expires time.Time
}

const maxAccessBytes = 64 << 10

var errInvalidAccess = errors.New("invalid provider access")

type accessMessage struct {
	Version   int    `json:"version"`
	Provider  string `json:"provider"`
	Kind      string `json:"kind"`
	Token     string `json:"token,omitempty"`
	TTL       int64  `json:"ttl_ns,omitzero"`
	AccountID string `json:"account_id,omitempty"`
	Residency string `json:"residency,omitempty"`
}

func validAccessField(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && httpguts.ValidHeaderFieldValue(value)
}

func newAccess(m accessMessage, now time.Time) (Access, error) {
	if m.Version != 1 || !validProviderName(m.Provider) {
		return Access{}, errInvalidAccess
	}
	a := Access{message: m}
	switch m.Kind {
	case "none", "api_key":
		if m.TTL != 0 || m.AccountID != "" || m.Residency != "" {
			return Access{}, errInvalidAccess
		}
		if m.Kind == "none" {
			if m.Token != "" {
				return Access{}, errInvalidAccess
			}
		} else if m.Provider == codexauth.Provider || !validAccessField(m.Token) {
			return Access{}, errInvalidAccess
		}
	case "oauth":
		ttl := time.Duration(m.TTL)
		if m.Provider != codexauth.Provider || ttl <= 0 || ttl > codexauth.MaxTokenLifetime ||
			!validAccessField(m.Token) || !validAccessField(m.AccountID) || m.Residency != "" && !validAccessField(m.Residency) {
			return Access{}, errInvalidAccess
		}
		a.expires = now.Add(ttl)
	default:
		return Access{}, errInvalidAccess
	}
	return a, nil
}

func NoAccess(name string) (Access, error) {
	return newAccess(accessMessage{Version: 1, Provider: name, Kind: "none"}, time.Time{})
}

func (a Access) MarshalBinary() ([]byte, error) {
	m := a.message
	if m.Version == 0 {
		return nil, errInvalidAccess
	}
	if !a.expires.IsZero() {
		m.TTL = int64(time.Until(a.expires))
		if m.TTL <= 0 {
			return nil, errInvalidAccess
		}
	}
	if len(m.Token)+len(m.Provider)+len(m.AccountID)+len(m.Residency) > maxAccessBytes {
		return nil, errInvalidAccess
	}
	data, err := json.Marshal(m)
	if err != nil || len(data) > maxAccessBytes {
		return nil, errInvalidAccess
	}
	return data, nil
}

func DecodeAccess(data []byte) (Access, error) {
	now := time.Now()
	var m accessMessage
	if len(data) == 0 || len(data) > maxAccessBytes || json.Unmarshal(data, &m, json.RejectUnknownMembers(true)) != nil {
		return Access{}, errInvalidAccess
	}
	return newAccess(m, now)
}

// ForProvider binds a validated reply to the request. The TTL accounts for the
// entire round trip, even if the two machines' wall clocks disagree. Reusing an
// in-process value must never move its original deadline forward.
func (a Access) ForProvider(name string, start time.Time) (access.Authorization, error) {
	m := a.message
	if m.Version == 0 || name != m.Provider {
		return access.Authorization{}, errInvalidAccess
	}
	expires := a.expires
	if !expires.IsZero() {
		if bound := start.Add(time.Duration(m.TTL)); bound.Before(expires) {
			expires = bound
		}
		if !time.Now().Before(expires) {
			return access.Authorization{}, errInvalidAccess
		}
	}
	return access.Authorization{Token: m.Token, AccountID: m.AccountID, Residency: m.Residency, ExpiresAt: expires}, nil
}

// ResolveAccess only consults the owner's catalog. The caller cannot supply an
// endpoint, a credential profile name or an environment variable in a request.
func (registry *Registry) ResolveAccess(ctx context.Context, name string, store CredentialStore, useEnvironment bool, client *http.Client) (Access, error) {
	if !validProviderName(name) {
		return Access{}, errors.New("invalid provider name")
	}
	spec, err := registry.Provider(name)
	if err != nil && !KnownCredentialProvider(name) {
		return Access{}, err
	}
	if spec.AuthNone {
		return NoAccess(name)
	}
	if name == codexauth.Provider {
		authorizer := CodexAuthorizer{Store: store, Client: client}
		tokens, err := authorizer.storedTokens(ctx, 2*time.Minute, accessCodexTokens)
		if err != nil {
			return Access{}, err
		}
		if !tokens.Valid() {
			return NoAccess(name)
		}
		now := time.Now()
		return newAccess(accessMessage{
			Version: 1, Provider: name, Kind: "oauth", Token: tokens.AccessToken,
			TTL: int64(tokens.ExpiresAt.Sub(now)), AccountID: tokens.AccountID, Residency: tokens.Residency,
		}, now)
	}

	var token string
	if useEnvironment {
		token = strings.TrimSpace(os.Getenv(registry.ProviderEnvironment(name)))
	}
	if token == "" {
		profile, err := store.Credential(name)
		if err != nil {
			return Access{}, err
		}
		if missingProfile(profile) {
			return NoAccess(name)
		}
		if profile.Provider != name || profile.Kind != "api_key" {
			return Access{}, fmt.Errorf("invalid credential profile for %s", name)
		}
		token, err = apiKeyToken(profile)
		if err != nil {
			return Access{}, fmt.Errorf("invalid API key for %s", name)
		}
	}
	return newAccess(accessMessage{Version: 1, Provider: name, Kind: "api_key", Token: token}, time.Time{})
}

func missingProfile(profile state.CredentialProfile) bool {
	return profile.Provider == "" && profile.Kind == "" && len(profile.Payload) == 0
}

func accessCodexTokens(profile state.CredentialProfile) (codexauth.Tokens, error) {
	if missingProfile(profile) {
		return codexauth.Tokens{}, nil
	}
	tokens, err := codexTokens(profile)
	if err != nil || !tokens.Valid() || !validAccessField(tokens.RefreshToken) || !validAccessField(tokens.AccessToken) ||
		!validAccessField(tokens.AccountID) || tokens.Residency != "" && !validAccessField(tokens.Residency) {
		return codexauth.Tokens{}, errors.New("invalid ChatGPT credential profile")
	}
	return tokens, nil
}

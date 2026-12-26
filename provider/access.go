package provider

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/levmv/skot/internal/modelconfig"
	"github.com/levmv/skot/internal/network"
	"github.com/levmv/skot/internal/state"
)

// AccessRequest identifies one model provider or web service by its exact
// lowercase catalog name. Authorize the caller for this name before resolving it.
type AccessRequest struct {
	Provider string
}

// AccessSource supplies credentials for an embedded application. It must support
// concurrent calls and honor cancellation. Return [NoAccess] for a confirmed
// absence and an error for failures or denied requests.
type AccessSource func(context.Context, AccessRequest) (Access, error)

// Access is an opaque result from [AccessResolver.ResolveAccess] or [NoAccess].
// Its zero value is invalid. The binary form can contain a usable secret.
type Access modelconfig.Access

// NoAccess reports that the owner has no credential for the named provider.
// This permits unauthenticated use of services where credentials are optional.
func NoAccess(name string) (Access, error) {
	value, err := modelconfig.NoAccess(name)
	return Access(value), err
}

// MarshalBinary encodes a reply for immediate delivery over a protected
// channel. Do not log, cache or replay these bytes. Token lifetimes are relative.
func (a Access) MarshalBinary() ([]byte, error) {
	return modelconfig.Access(a).MarshalBinary()
}

// UnmarshalBinary decodes a single reply, clearing a on failure.
func (a *Access) UnmarshalBinary(data []byte) error {
	value, err := modelconfig.DecodeAccess(data)
	*a = Access(value)
	return err
}

func (Access) String() string               { return "[REDACTED]" }
func (a Access) GoString() string           { return a.String() }
func (a Access) LogValue() slog.Value       { return slog.StringValue(a.String()) }
func (Access) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }

// AccessConfig selects the credentials and catalog used by [OpenAccessResolver].
type AccessConfig struct {
	// Home selects the Skot configuration directory. Empty uses ~/.skot
	// unless Credentials is supplied, which skips the local configuration files.
	Home string
	// Providers adds to or overrides the provider definitions in models.json.
	Providers map[string]ProviderConfig
	// ProxyURL overrides the OAuth proxy from config.json and the environment.
	ProxyURL string
	// Credentials is authoritative when supplied. Otherwise provider environment
	// variables take precedence over keys stored in Home.
	Credentials CredentialStore
	// HTTPClient is borrowed for OAuth. It controls proxy settings and cannot
	// be combined with ProxyURL.
	HTTPClient *http.Client
}

// AccessResolver issues credentials without opening a session. One resolver
// serves one account per provider and may be shared by concurrent callers.
type AccessResolver struct {
	registry       *modelconfig.Registry
	store          CredentialStore
	useEnvironment bool
	client         *http.Client
	ownsClient     bool

	mu        sync.Mutex
	lifetime  context.Context
	cancel    context.CancelFunc
	active    sync.WaitGroup
	closeOnce sync.Once
}

// OpenAccessResolver loads provider and network settings once. The caller
// retains ownership of any supplied credential store and HTTP client.
func OpenAccessResolver(cfg AccessConfig) (*AccessResolver, error) {
	proxyURL := strings.TrimSpace(cfg.ProxyURL)
	if cfg.HTTPClient != nil && proxyURL != "" {
		return nil, errors.New("HTTPClient and ProxyURL cannot be used together")
	}
	var providers map[string]ProviderConfig
	store := cfg.Credentials
	if store == nil || strings.TrimSpace(cfg.Home) != "" {
		home, err := state.ResolveHome(cfg.Home)
		if err != nil {
			return nil, err
		}
		settings, err := state.ReadSettings(home)
		if err != nil {
			return nil, err
		}
		if proxyURL == "" {
			proxyURL = settings.Proxy
		}
		providers, err = state.ReadModelProviders(home)
		if err != nil {
			return nil, err
		}
		if store == nil {
			store, err = state.OpenCredentials(home)
			if err != nil {
				return nil, err
			}
		}
	}
	if files, ok := store.(*state.Store); ok {
		store = files.ForAccess()
	}
	registry, err := modelconfig.NewRegistry(providers, cfg.Providers)
	if err != nil {
		return nil, err
	}
	client := cfg.HTTPClient
	if client == nil {
		proxy, err := network.Proxy(proxyURL)
		if err != nil {
			return nil, err
		}
		client = network.NewHTTPClient(proxy)
	}
	lifetime, cancel := context.WithCancel(context.Background())
	return &AccessResolver{
		registry: registry, store: store, useEnvironment: cfg.Credentials == nil,
		client: client, ownsClient: cfg.HTTPClient == nil,
		lifetime: lifetime, cancel: cancel,
	}, nil
}

// ResolveAccess reads the current credential and saves any OAuth rotation before
// returning. The result never includes a refresh token.
func (r *AccessResolver) ResolveAccess(ctx context.Context, req AccessRequest) (Access, error) {
	if err := ctx.Err(); err != nil {
		return Access{}, err
	}
	r.mu.Lock()
	if r.lifetime.Err() != nil {
		r.mu.Unlock()
		return Access{}, errors.New("access resolver is closed")
	}
	r.active.Add(1)
	r.mu.Unlock()
	defer r.active.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.lifetime, cancel)
	defer stop()

	value, err := r.registry.ResolveAccess(ctx, req.Provider, r.store, r.useEnvironment, r.client)
	// In particular, never hide a failure to persist rotating credentials.
	if err != nil {
		return Access{}, err
	}
	if err := ctx.Err(); err != nil {
		return Access{}, err
	}
	if err := r.lifetime.Err(); err != nil {
		return Access{}, err
	}
	return Access(value), nil
}

// Close stops new requests, cancels lock waits and waits for in-flight OAuth
// exchanges to finish saving their results.
func (r *AccessResolver) Close() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.cancel()
		r.mu.Unlock()
		r.active.Wait()
		if r.ownsClient {
			r.client.CloseIdleConnections()
		}
	})
	return nil
}

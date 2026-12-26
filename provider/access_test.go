package provider_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/levmv/skot/provider"
)

func openResolver(t *testing.T, cfg provider.AccessConfig) *provider.AccessResolver {
	t.Helper()
	r, err := provider.OpenAccessResolver(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func resolve(t *testing.T, r *provider.AccessResolver, name string) provider.Access {
	t.Helper()
	a, err := r.ResolveAccess(t.Context(), provider.AccessRequest{Provider: name})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestResolverUsesOwnerCatalogAndIsolatesExplicitStores(t *testing.T) {
	t.Setenv("SKOT_ROUTER_KEY", "environment-secret")
	t.Setenv("HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".skot"), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(`{"providers":{"router":{"base_url":"https://example.test","api":"responses","api_key_env":"SKOT_ROUTER_KEY"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	local := openResolver(t, provider.AccessConfig{Home: home})
	explicit := openResolver(t, provider.AccessConfig{
		Home: home, Credentials: fixedCredentials{"stored-secret"},
		Providers: map[string]provider.ProviderConfig{"deepseek": {Auth: new("none")}},
	})
	empty := openResolver(t, provider.AccessConfig{Home: home, Credentials: fixedCredentials{}})
	isolated := openResolver(t, provider.AccessConfig{Credentials: fixedCredentials{}})
	for _, test := range []struct {
		resolver   *provider.AccessResolver
		name, want string
	}{
		{local, "router", "environment-secret"},
		{explicit, "router", "stored-secret"},
		{explicit, "deepseek", ""},
		{empty, "router", ""},
		{isolated, "ollama", ""},
		{isolated, "tavily", ""},
	} {
		a := resolve(t, test.resolver, test.name)
		data, err := a.MarshalBinary()
		if err != nil || len(data) == 0 {
			t.Fatalf("marshal %s: %v", test.name, err)
		}
		if test.want == "" {
			absent, _ := provider.NoAccess(test.name)
			if a != absent {
				t.Errorf("expected NoAccess for %s", test.name)
			}
		} else if !bytes.Contains(data, []byte(test.want)) {
			t.Errorf("wrong credential for %s", test.name)
		}
		var copy provider.Access
		if err := copy.UnmarshalBinary(data); err != nil || copy != a {
			t.Errorf("round trip: %v", err)
		}
	}
	for _, name := range []string{" router", "Router", "router ", "a/b", "..", ""} {
		if _, err := provider.NoAccess(name); err == nil {
			t.Errorf("accepted name %q", name)
		}
		if _, err := local.ResolveAccess(t.Context(), provider.AccessRequest{Provider: name}); err == nil {
			t.Errorf("resolved name %q", name)
		}
	}
	if _, err := isolated.ResolveAccess(t.Context(), provider.AccessRequest{Provider: "router"}); err == nil {
		t.Error("resolved a provider outside the owner's catalog")
	}
}

func TestResolverProxySelection(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"proxy":"invalid"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.OpenAccessResolver(provider.AccessConfig{Home: home}); err == nil {
		t.Error("ignored invalid proxy in config.json")
	}
	openResolver(t, provider.AccessConfig{Home: home, ProxyURL: "https://proxy.test"})
	openResolver(t, provider.AccessConfig{Home: home, HTTPClient: http.DefaultClient})
	if _, err := provider.OpenAccessResolver(provider.AccessConfig{Home: home, ProxyURL: "https://proxy.test", HTTPClient: http.DefaultClient}); err == nil {
		t.Error("accepted competing proxy settings")
	}
}

func TestResolverRejectsBrokenProfiles(t *testing.T) {
	home := t.TempDir()
	legacy := `{"defaults":{"openai":"other","anthropic":"gone","google":"empty","openai-codex":"incomplete"},"profiles":{
        "other":{"provider":"deepseek","kind":"api_key","payload":{"token":"foreign-key"}},
        "empty":{"provider":"google","kind":"api_key","payload":{"token":""}},
        "incomplete":{"provider":"openai-codex","kind":"oauth","payload":{"access_token":"token","account_id":"account"}}
    }}`
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := provider.OpenCredentials(home)
	if err != nil {
		t.Fatal(err)
	}
	r := openResolver(t, provider.AccessConfig{Credentials: store})
	for _, name := range []string{"openai", "anthropic", "google", "openai-codex"} {
		if _, err := r.ResolveAccess(t.Context(), provider.AccessRequest{Provider: name}); err == nil {
			t.Errorf("treated corrupt profile for %s as present or absent", name)
		}
	}
	if p, err := store.Credential("openai"); err != nil || p.Provider != "" {
		t.Error("changed local credential lookup")
	}
}

func TestAccessIsOpaqueAndRejectsMalformedReplies(t *testing.T) {
	const secret = "holder-secret"
	r := openResolver(t, provider.AccessConfig{Credentials: fixedCredentials{secret}})
	a := resolve(t, r, "openai")
	var logs bytes.Buffer
	fmt.Fprintf(&logs, "%v %+v %#v", a, a, a)
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("access", "reply", a)
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String()+string(data), secret) {
		t.Error("access leaked into diagnostics")
	}
	wire, _ := a.MarshalBinary()
	for _, raw := range [][]byte{nil, wire[:len(wire)-1], bytes.Repeat([]byte(" "), 65537),
		[]byte(`{"version":2,"provider":"openai","kind":"none"}`),
		[]byte(`{"version":1,"provider":"OpenAI","kind":"none"}`),
		[]byte(`{"version":1,"provider":"openai-codex","kind":"api_key","token":"key"}`),
		[]byte(`{"version":1,"provider":"openai-codex","kind":"oauth","token":"a","account_id":"b","ttl_ns":9223372036854775807}`),
		[]byte(`{"version":1,"provider":"openai-codex","kind":"oauth","token":"a","account_id":"b","ttl_ns":9223372036854775808}`),
	} {
		decoded := a
		if err := decoded.UnmarshalBinary(raw); err == nil || decoded != (provider.Access{}) {
			t.Error("invalid reply accepted or old credential retained")
		}
		if _, err := decoded.MarshalBinary(); err == nil {
			t.Error("serialized invalid access")
		}
	}
	large := openResolver(t, provider.AccessConfig{Credentials: fixedCredentials{strings.Repeat("x", 65536)}})
	if _, err := resolve(t, large, "openai").MarshalBinary(); err == nil {
		t.Error("serialized oversized message")
	}
}

func expiringChatGPTStore(t *testing.T) provider.CredentialStore {
	t.Helper()
	const name = "openai-codex"
	store, err := provider.OpenCredentials(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = store.UpdateCredential(t.Context(), name, func(provider.Credential) (provider.Credential, error) {
		payload, err := json.Marshal(map[string]any{
			"access_token": "previous", "refresh_token": "old-private", "account_id": "account",
			"expires_at": time.Now().Add(110 * time.Second),
		})
		return provider.Credential{Provider: name, Kind: "oauth", Payload: payload}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

var refreshedToken = "jwt." + base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"account","chatgpt_compute_residency":"eu"}}`)) + ".signature"

func rotationResponse() *http.Response {
	body := fmt.Sprintf(`{"access_token":%q,"refresh_token":"rotated-private","expires_in":3600}`, refreshedToken)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
}

func TestResolverSharesRefreshAndPersistsRotationAfterCancellation(t *testing.T) {
	const name = "openai-codex"
	store := expiringChatGPTStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var exchanges atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if exchanges.Add(1) == 1 {
			close(started)
			<-release
		}
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return rotationResponse(), nil
	})}
	r := openResolver(t, provider.AccessConfig{Credentials: store, HTTPClient: client})
	req := provider.AccessRequest{Provider: name}
	first := make(chan error, 1)
	go func() { _, err := r.ResolveAccess(ctx, req); first <- err }()
	select {
	case <-started:
	case err := <-first:
		t.Fatalf("expected refresh in two-minute window: %v", err)
	}
	second := make(chan error, 1)
	go func() {
		a, err := r.ResolveAccess(t.Context(), req)
		if err == nil {
			var data []byte
			data, err = a.MarshalBinary()
			if !bytes.Contains(data, []byte(refreshedToken)) || bytes.Contains(data, []byte("private")) || bytes.Contains(data, []byte("refresh_token")) {
				t.Error("wrong OAuth fields on the wire")
			}
			if err == nil {
				err = a.UnmarshalBinary(data)
			}
		}
		second <- err
	}()
	cancel()
	close(release)
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("initiator: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	saved, err := store.Credential(name)
	if err != nil || !bytes.Contains(saved.Payload, []byte("rotated-private")) || exchanges.Load() != 1 {
		t.Fatalf("rotation was not saved once: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ResolveAccess(t.Context(), req); err == nil {
		t.Fatal("closed resolver accepted new request")
	}
}

type failingRotationStore struct {
	provider.CredentialStore
	current  provider.Credential
	writeErr error
}

func (s *failingRotationStore) UpdateCredential(_ context.Context, _ string, update func(provider.Credential) (provider.Credential, error)) error {
	if _, err := update(s.current); err != nil {
		return err
	}
	return s.writeErr
}

func TestResolverReportsRotationFailures(t *testing.T) {
	req := provider.AccessRequest{Provider: "openai-codex"}
	store := &failingRotationStore{CredentialStore: expiringChatGPTStore(t), writeErr: errors.New("write failed")}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		cancel()
		return rotationResponse(), nil
	})}
	r := openResolver(t, provider.AccessConfig{Credentials: store, HTTPClient: client})
	// A lock waiter may find a different profile when it acquires the lock.
	store.current = provider.Credential{Provider: req.Provider, Kind: "api_key"}
	if _, err := r.ResolveAccess(ctx, req); err == nil || errors.Is(err, store.writeErr) || ctx.Err() != nil {
		t.Fatalf("accepted a damaged replacement profile: %v", err)
	}
	current, err := store.Credential(req.Provider)
	if err != nil {
		t.Fatal(err)
	}
	store.current = current
	if _, err := r.ResolveAccess(ctx, req); !errors.Is(err, store.writeErr) || ctx.Err() == nil {
		t.Fatalf("lost persistence failure on cancellation: %v", err)
	}
}

type borrowedTransport struct {
	roundTripFunc
	closed bool
}

func (transport *borrowedTransport) CloseIdleConnections() { transport.closed = true }

func TestResolverCloseCancelsLockWaitAndPreservesBorrowedClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := expiringChatGPTStore(t)
		transport := &borrowedTransport{roundTripFunc: func(*http.Request) (*http.Response, error) {
			return nil, errors.New("unexpected OAuth exchange")
		}}
		r := openResolver(t, provider.AccessConfig{Credentials: store, HTTPClient: &http.Client{Transport: transport}})
		locked, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- store.UpdateCredential(t.Context(), "openai-codex", func(c provider.Credential) (provider.Credential, error) {
				close(locked)
				<-release
				return c, nil
			})
		}()
		<-locked
		result := make(chan error, 1)
		go func() {
			_, err := r.ResolveAccess(t.Context(), provider.AccessRequest{Provider: "openai-codex"})
			result <- err
		}()
		synctest.Wait()
		if err := r.Close(); err != nil {
			t.Error(err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("lock wait: %v", err)
		}
		if transport.closed {
			t.Error("resolver closed the caller's HTTP connections")
		}
	})
}

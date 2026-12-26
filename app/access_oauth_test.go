package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/levmv/skot/internal/modelconfig"
	"github.com/levmv/skot/model"
	"github.com/levmv/skot/provider"
)

func TestExternalOAuthRotationAndAccountBinding(t *testing.T) {
	t.Run("account changed", func(t *testing.T) { testExternalOAuthRotation(t, false) })
	t.Run("logged out", func(t *testing.T) { testExternalOAuthRotation(t, true) })
}

func testExternalOAuthRotation(t *testing.T, loggedOut bool) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store, source := accessOwner(t)
		tokens := testCodexTokens()
		tokens.AccessToken = "original-bearer"
		tokens.ExpiresAt = time.Now().Add(4 * time.Minute)
		saveTestCodexTokens(t, store, tokens)
		calls := 0
		application := openExternalApp(t, Config{
			Home: t.TempDir(), Root: t.TempDir(), ModelURI: "openai-codex/gpt-6-astra", ToolSet: ToolSetNone,
			AccessSource: func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
				calls++
				if calls == 2 {
					return provider.Access{}, errors.New("source denied access")
				}
				a, err := source(ctx, req)
				if err != nil {
					return provider.Access{}, err
				}
				raw, err := a.MarshalBinary()
				if err != nil {
					return provider.Access{}, err
				}
				if calls == 1 {
					time.Sleep(10 * time.Second)
				}
				var reply provider.Access
				err = reply.UnmarshalBinary(raw)
				return reply, err
			},
		})

		sent := 0
		client := &http.Client{Transport: appRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent++
			if r.Header.Get("Authorization") != "Bearer "+tokens.AccessToken ||
				r.Header.Get("ChatGPT-Account-Id") != "account-1" || r.Header.Get("x-openai-internal-codex-residency") != "eu" {
				t.Error("wrong model authorization")
			}
			if sent == 1 {
				return codexResponse(401, `{"error":{"message":"unauthorized"}}`), nil
			}
			return codexResponse(200, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"original-bearer renewed-bearer"}]}]}}`+"\n\n"), nil
		})}
		route := testResolvedRoute(t, "openai-codex/gpt-6-astra", "", "", 0)
		// The shared zstd encoder must not outlive a synctest clock.
		route.RequestEncoding = ""
		backend, _, err := modelconfig.BuildBackend(ctx, route, nil, modelconfig.BackendOptions{External: application.config.external.lookup, HTTPClient: client})
		if err != nil {
			t.Fatal(err)
		}
		complete := func() (model.Response, error) {
			return backend.Complete(ctx, model.Request{Items: []model.Item{{Kind: model.ItemUserText, Text: "hello"}}}, nil)
		}
		if _, err := complete(); err == nil || sent != 1 || calls != 1 {
			t.Fatalf("401: %v, sent=%d calls=%d", err, sent, calls)
		}

		quotaClient := &http.Client{Transport: appRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "Bearer original-bearer" {
				t.Error("wrong quota authorization")
			}
			return accountQuotaResponse(20, time.Now().Add(time.Hour)), nil
		})}
		if err := application.refreshAccountQuota(ctx, quotaClient); err != nil {
			t.Fatal(err)
		}
		// Including transport latency, refresh is due three minutes after the first request.
		time.Sleep(169 * time.Second)
		if _, err := complete(); err != nil || sent != 2 || calls != 1 {
			t.Fatalf("early refresh: sent=%d calls=%d, %v", sent, calls, err)
		}
		time.Sleep(time.Second)
		if _, err := complete(); !errors.Is(err, model.ErrRequestNotSent) || calls != 2 || sent != 2 {
			t.Fatalf("used a stale token: %v calls=%d sent=%d", err, calls, sent)
		}

		tokens.AccessToken = "renewed-bearer"
		tokens.ExpiresAt = time.Now().Add(3 * time.Minute)
		saveTestCodexTokens(t, store, tokens)
		_, err = complete()
		if err != nil || calls != 3 || sent != 3 {
			t.Fatalf("rotation: %v, calls=%d sent=%d", err, calls, sent)
		}
		if application.config.masker.Redact("original-bearer renewed-bearer") != "[REDACTED] [REDACTED]" {
			t.Error("lost redaction after rotation")
		}
		if application.AccountQuota().RemainingPercent != 80 {
			t.Fatal("rotation lost account quota")
		}

		// Generation loses access while a quota response is in flight.
		time.Sleep(119 * time.Second)
		started, release := make(chan struct{}), make(chan struct{})
		delayed := &http.Client{Transport: appRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			close(started)
			<-release
			return accountQuotaResponse(30, time.Now().Add(time.Hour)), nil
		})}
		done := make(chan error, 1)
		go func() { done <- application.refreshAccountQuota(ctx, delayed) }()
		<-started
		if loggedOut {
			err := store.UpdateCredential(ctx, "openai-codex", func(provider.Credential) (provider.Credential, error) {
				return provider.Credential{}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
		} else {
			tokens.AccountID = "account-2"
			tokens.ExpiresAt = time.Now().Add(time.Hour)
			saveTestCodexTokens(t, store, tokens)
		}
		time.Sleep(time.Second)
		_, err = complete()
		close(release)
		if quotaErr := <-done; quotaErr != nil {
			t.Fatal(quotaErr)
		}
		if !errors.Is(err, model.ErrRequestNotSent) || errors.Is(err, model.ErrInvalidRequest) != loggedOut || sent != 3 {
			t.Fatalf("lost access: %v sent=%d", err, sent)
		}
		if err := application.refreshAccountQuota(ctx, quotaClient); err != nil || calls != 4 || application.AccountQuota().Window != 0 {
			t.Fatalf("stale quota or immediate retry: %v calls=%d", err, calls)
		}
	})
}

func TestExternalOAuthLifetimeCannotBeExtendedByDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, source := accessOwner(t)
		tokens := testCodexTokens()
		tokens.ExpiresAt = time.Now().Add(3 * time.Minute)
		saveTestCodexTokens(t, store, tokens)
		a, err := source(t.Context(), provider.AccessRequest{Provider: "openai-codex"})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(170 * time.Second)
		calls := 0
		cache := newAccessCache(func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
			calls++
			if calls == 1 {
				return a, nil
			}
			data, err := a.MarshalBinary()
			if err != nil {
				return provider.Access{}, err
			}
			time.Sleep(6 * time.Second)
			var reply provider.Access
			err = reply.UnmarshalBinary(data)
			return reply, err
		}, &secretMasker{}, nil)
		defer cache.close()
		for range 2 {
			auth, err := cache.lookup(t.Context(), "openai-codex", true)
			if err != nil || time.Until(auth.ExpiresAt) != 10*time.Second || calls != 1 {
				t.Fatalf("remaining lifetime: %s, %v, calls=%d", time.Until(auth.ExpiresAt), err, calls)
			}
		}
		time.Sleep(5 * time.Second)
		if _, err := cache.lookup(t.Context(), "openai-codex", true); err == nil || !strings.Contains(err.Error(), "external") || calls != 2 {
			t.Fatalf("expired in transit: %v calls=%d", err, calls)
		}
		if _, err := a.MarshalBinary(); err == nil {
			t.Fatal("encoded an expired token")
		}
	})
}

package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/internal/modelconfig"
	"github.com/levmv/skot/internal/webtools"
	"github.com/levmv/skot/provider"
)

func TestWebCatalogIncludesPublicSearchWithoutCredentials(t *testing.T) {
	clearWebCredentialEnvironment(t)
	application, err := Open(context.Background(), Config{
		Home: t.TempDir(), Root: t.TempDir(), ModelURI: "deepseek/test",
		Interactive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	if names := availableApplicationTools(t, application); !strings.Contains(names, "web_fetch") || !strings.Contains(names, "web_search") {
		t.Fatalf("tools without search credential = %q", names)
	}
}

func TestCancelledWebLoginDoesNotStoreCredential(t *testing.T) {
	clearWebCredentialEnvironment(t)
	home := t.TempDir()
	application, err := Open(context.Background(), Config{
		Home: home, Root: t.TempDir(), ModelURI: "deepseek/test",
		Interactive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := application.Login(cancelled, "keenable", "temporary-token"); err == nil {
		t.Fatal("cancelled login succeeded")
	}
	if token, _, err := modelconfig.CredentialForProvider(application.config.settings, "keenable", true); err != nil || token != "" {
		t.Fatalf("credential after cancelled login = %q, %v", token, err)
	}
}

func TestProviderStatusesIncludeWebServices(t *testing.T) {
	clearWebCredentialEnvironment(t)
	application, err := Open(context.Background(), Config{
		Home: t.TempDir(), Root: t.TempDir(), ModelURI: "deepseek/test",
		Interactive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer application.Close()
	statuses, err := application.ProviderStatuses()
	if err != nil {
		t.Fatal(err)
	}
	descriptions := make(map[string]string, len(statuses))
	toolServices := make(map[string]bool, len(statuses))
	for _, status := range statuses {
		descriptions[status.Name] = status.Description
		toolServices[status.Name] = status.ToolService
	}
	if descriptions["keenable"] != "web search and fetch" || descriptions["tavily"] != "web search" || descriptions["firecrawl"] != "web fetch" || descriptions["exa"] != "web search and fetch" {
		t.Fatalf("provider statuses = %#v", descriptions)
	}
	if toolServices["deepseek"] || !toolServices["keenable"] || !toolServices["tavily"] || !toolServices["firecrawl"] || !toolServices["exa"] {
		t.Fatalf("tool service statuses = %#v", toolServices)
	}
}

func availableApplicationTools(t *testing.T, application *Application) string {
	t.Helper()
	application.mu.RLock()
	toolSets, toolSet := application.config.toolSets, application.state.toolSet
	tools := append([]agent.Tool(nil), application.config.tools...)
	application.mu.RUnlock()
	selected, err := toolSets.Tools(tools, toolSet)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(selected))
	for _, tool := range selected {
		names = append(names, tool.Spec.Name)
	}
	return strings.Join(names, ",")
}

func clearWebCredentialEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"KEENABLE_API_KEY", "TAVILY_API_KEY", "EXA_API_KEY", "FIRECRAWL_API_KEY"} {
		t.Setenv(name, "")
	}
}

func TestExternalWebLookupIsLazyAndCannotDowngradeToAnonymous(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store, source := accessOwner(t)
		if err := store.SetAPIKey(t.Context(), "tavily", "web-key"); err != nil {
			t.Fatal(err)
		}
		var lookups []string
		cache := newAccessCache(func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
			lookups = append(lookups, req.Provider)
			if req.Provider == "keenable" {
				if len(lookups) == 1 {
					return provider.Access{}, errors.New("sensitive denial")
				}
				<-ctx.Done()
				return provider.Access{}, ctx.Err()
			}
			return source(ctx, req)
		}, &secretMasker{}, nil)
		defer cache.close()
		attempts := 0
		client := &http.Client{Transport: appRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			if r.URL.Host != "api.tavily.com" || r.Header.Get("Authorization") != "Bearer web-key" {
				t.Errorf("unexpected request to %s", r.URL)
			}
			return codexResponse(200, `{"results":[{"title":"answer","url":"https://example.test"}]}`), nil
		})}
		catalog := webtools.NewExternal(cache.lookup, client)
		fetch, search := catalog[0], catalog[1]
		if _, err := fetch.Run(t.Context(), `{"url":"file:///tmp/private"}`); err == nil {
			t.Error("accepted a non-HTTP URL")
		}
		if _, err := search.Run(t.Context(), `{"query":" "}`); err == nil || len(lookups) != 0 {
			t.Fatal("invalid input triggered credential lookup")
		}
		for range 2 {
			start := time.Now()
			out, err := search.Run(t.Context(), `{"query":"hello"}`)
			if err != nil || !strings.Contains(out.Content.Text(), "answer") || time.Since(start) > 20*time.Second {
				t.Fatalf("search: %s %v after %v", out.Content.Text(), err, time.Since(start))
			}
		}
		synctest.Wait()
		if attempts != 2 || strings.Join(lookups, ",") != "keenable,tavily,keenable" {
			t.Errorf("lookups %v, requests %d", lookups, attempts)
		}
	})
}

func TestExternalSearchRequiresConfirmedAbsenceForPublicAccess(t *testing.T) {
	denied := true
	cache := newAccessCache(func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
		if req.Provider == "keenable" && denied {
			return provider.Access{}, errors.New("private reason")
		}
		return provider.NoAccess(req.Provider)
	}, &secretMasker{}, nil)
	defer cache.close()
	attempts := 0
	client := &http.Client{Transport: appRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		if r.URL.Host != "api.keenable.ai" || r.URL.Path != "/v1/search/public" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request to %s", r.URL)
		}
		return codexResponse(200, `{"results":[{"title":"answer","url":"https://example.test"}]}`), nil
	})}
	search := webtools.NewExternal(cache.lookup, client)[1]
	const query = `{"query":"hello"}`
	if _, err := search.Run(t.Context(), query); err == nil || !strings.Contains(err.Error(), "keenable") || strings.Contains(err.Error(), "private reason") || attempts != 0 {
		t.Fatalf("denied: %v, attempts=%d", err, attempts)
	}
	denied = false
	if _, err := search.Run(t.Context(), query); err != nil || attempts != 1 {
		t.Fatalf("anonymous: %v, attempts=%d", err, attempts)
	}
}

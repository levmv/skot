package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/internal/state"
	"github.com/levmv/skot/model"
	"github.com/levmv/skot/provider"
)

func accessOwner(t *testing.T) (*state.Store, provider.AccessSource) {
	t.Helper()
	store, err := state.OpenCredentials(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := provider.OpenAccessResolver(provider.AccessConfig{Credentials: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resolver.Close() })
	return store, resolver.ResolveAccess
}

func openExternalApp(t *testing.T, cfg Config) *Application {
	t.Helper()
	application, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := application.Close(); err != nil {
			t.Error(err)
		}
	})
	return application
}

func TestExternalAccessSharedByModelsCompactionAndChildSessions(t *testing.T) {
	ctx := t.Context()
	home := t.TempDir()
	t.Setenv("DEEPSEEK_API_KEY", "local-key")
	if err := os.Mkdir(filepath.Join(home, "store.bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer remote-key" {
			t.Error("wrong credential")
		}
		writeChildTestAnswer(t, w, "echo remote-key")
	}))
	server.Start()
	store, source := accessOwner(t)
	if err := store.SetAPIKey(ctx, "deepseek", "remote-key"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	cfg := childTestConfig(home, t.TempDir(), "", false)
	cfg.ContextWindow = 1_000_000
	cfg.SaveSession = true
	cfg.Providers = map[string]ProviderConfig{"deepseek": {BaseURL: new(server.URL), API: new("chat_completions")}}
	cfg.AccessSource = func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
		calls.Add(1)
		a, err := source(ctx, req)
		if err != nil {
			return a, err
		}
		raw, err := a.MarshalBinary()
		if err != nil {
			return provider.Access{}, err
		}
		var decoded provider.Access
		err = decoded.UnmarshalBinary(raw)
		return decoded, err
	}
	application := openExternalApp(t, cfg)
	if calls.Load() != 1 || requests.Load() != 0 {
		t.Fatal("expected an early credential check without a model request")
	}
	if err := store.SetAPIKey(ctx, "deepseek", "replacement-key"); err != nil {
		t.Fatal(err)
	}
	run := func(input string) {
		t.Helper()
		result, err := application.Run(ctx, input, func(event agent.Event) {
			if strings.Contains(event.Text, "remote-key") {
				t.Error("event contains key")
			}
		})
		if err != nil || result.Answer != "echo [REDACTED]" {
			t.Fatalf("answer %q, %v", result.Answer, err)
		}
	}
	run(strings.Repeat("x", 132*1024))
	run("recent work")
	if _, err := application.Compact(ctx); err != nil {
		t.Fatal(err)
	}
	if err := application.SwitchModel(ctx, "deepseek/second", "", ""); err != nil {
		t.Fatal(err)
	}
	parent := application.SessionID()
	tool := childTestTool(t, application)
	start := runChildTestTool(t, tool, parent, childToolArgs{Action: "start", Prompt: "child"})
	id := strings.Fields(start.Content.Text())[1]
	result := runChildTestTool(t, tool, parent, childToolArgs{Action: "check", IDs: []string{id}, Wait: "all"})
	if !strings.Contains(result.Content.Text(), "echo [REDACTED]") {
		t.Fatalf("child output: %s", result.Content.Text())
	}
	if _, err := application.ClearSession(ctx); err != nil {
		t.Fatal(err)
	}
	run("new session")
	if _, err := application.ResumeSession(ctx, parent); err != nil {
		t.Fatal(err)
	}
	run("resumed")
	if calls.Load() != 1 || requests.Load() != 6 {
		t.Fatalf("issues=%d model requests=%d", calls.Load(), requests.Load())
	}
	if raw, err := os.ReadFile(filepath.Join(home, "auth.json")); err != nil || string(raw) != "untouched" {
		t.Error("modified local credentials")
	}
	if got := os.Getenv("DEEPSEEK_API_KEY"); got != "local-key" {
		t.Error("changed environment")
	}
	if application.config.masker.Redact("local-key replacement-key") != "local-key replacement-key" {
		t.Error("masker read unrelated secrets")
	}
	other := openExternalApp(t, cfg)
	if calls.Load() != 2 || other.config.masker.Redact("remote-key replacement-key") != "remote-key [REDACTED]" {
		t.Error("applications shared access or redaction state")
	}
}

func TestExternalAccessFailuresAreUnsentAndNeverRetried(t *testing.T) {
	for _, scenario := range []string{"missing", "rejected", "wrong provider", "empty reply"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			cfg := Config{
				Home: t.TempDir(), Root: t.TempDir(), ToolSet: ToolSetNone,
				ModelURI: "deepseek/deepseek-flash", Interactive: true, RetryBudget: 2 * time.Second,
				AccessSource: func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
					calls.Add(1)
					switch scenario {
					case "missing":
						return provider.NoAccess(req.Provider)
					case "wrong provider":
						return provider.NoAccess("openai")
					case "rejected":
						return provider.Access{}, fmt.Errorf("private-diagnostic: %w", context.DeadlineExceeded)
					default:
						return provider.Access{}, nil
					}
				},
			}
			application := openExternalApp(t, cfg)
			statuses, err := application.ProviderStatuses()
			if err != nil {
				t.Fatal(err)
			}
			for _, status := range statuses {
				if status.Source != "external" || status.BrowserLogin {
					t.Errorf("status: %+v", status)
				}
			}
			if err := application.Login(t.Context(), "deepseek", "local"); err == nil {
				t.Error("local login allowed")
			}
			if err := application.Logout(t.Context(), "deepseek"); err == nil {
				t.Error("local logout allowed")
			}
			if _, err := application.BeginBrowserLogin(t.Context(), "openai-codex"); err == nil {
				t.Error("browser login allowed")
			}
			if calls.Load() != 0 {
				t.Error("unexpected startup access")
			}
			for range 2 {
				attempts := 0
				_, err := application.Run(t.Context(), "hello", func(event agent.Event) {
					if event.Kind == agent.EventModelAttemptStarted {
						attempts++
					}
					if event.Kind == agent.EventModelRetryScheduled || strings.Contains(event.Text, "private-diagnostic") {
						t.Errorf("unexpected event: %+v", event)
					}
				})
				if !errors.Is(err, model.ErrRequestNotSent) || errors.Is(err, model.ErrInvalidRequest) != (scenario == "missing") ||
					errors.Is(err, context.DeadlineExceeded) || errors.Is(err, model.ErrProviderFailure) || attempts != 1 ||
					strings.Contains(err.Error(), "private-diagnostic") || strings.Contains(err.Error(), "/login") || !strings.Contains(err.Error(), "external") {
					t.Fatalf("attempts=%d, error=%v", attempts, err)
				}
			}
			expected := int32(2)
			if scenario == "missing" {
				expected = 1
			}
			if calls.Load() != expected {
				t.Errorf("got %d calls, want %d", calls.Load(), expected)
			}
			records, err := application.state.session.journal.Records(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(records)
			if err != nil || strings.Contains(string(raw), "private-diagnostic") {
				t.Errorf("unsafe journal: %v", err)
			}
		})
	}
}

func TestOptionalExternalAccessRequiresConfirmedAbsence(t *testing.T) {
	var requests, calls atomic.Int32
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected authorization")
		}
		writeChildTestAnswer(t, w, "ok")
	}))
	server.Start()
	cfg := Config{
		Home: t.TempDir(), Root: t.TempDir(), ModelURI: "ollama/test", ToolSet: ToolSetNone,
		Providers: map[string]ProviderConfig{
			"ollama": {BaseURL: new(server.URL)},
			"public": {BaseURL: new(server.URL), API: new("chat_completions"), Auth: new("none")},
		},
		AccessSource: func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
			if calls.Add(1) == 1 {
				return provider.Access{}, errors.New("denied")
			}
			return provider.NoAccess(req.Provider)
		},
	}
	application := openExternalApp(t, cfg)
	statuses, err := application.ProviderStatuses()
	if err != nil || !slices.ContainsFunc(statuses, func(s ProviderStatus) bool { return s.Name == "public" && s.Source == "not required" }) {
		t.Fatalf("statuses=%v, %v", statuses, err)
	}
	if calls.Load() != 0 {
		t.Fatal("optional credential checked at startup")
	}
	if _, err := application.Run(t.Context(), "one", nil); !errors.Is(err, model.ErrRequestNotSent) || requests.Load() != 0 {
		t.Fatalf("requested after denial: %v", err)
	}
	for _, uri := range []string{"ollama/test", "ollama/other", "public/test"} {
		if err := application.SwitchModel(t.Context(), uri, "", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := application.Run(t.Context(), "test", nil); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 3 || calls.Load() != 2 {
		t.Errorf("requests=%d calls=%d", requests.Load(), calls.Load())
	}
}

func TestExternalAccessCoalescesWaitersAndReleasesThemOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		release := make(chan struct{})
		cache := newAccessCache(func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
			calls++
			<-release
			return provider.Access{}, errors.New("offline")
		}, &secretMasker{}, nil)
		ctx, cancel := context.WithCancel(t.Context())
		one := make(chan error, 1)
		go func() { _, err := cache.lookup(ctx, "deepseek", true); one <- err }()
		synctest.Wait()
		rest := make(chan error, 100)
		for range 100 {
			go func() { _, err := cache.lookup(t.Context(), "deepseek", true); rest <- err }()
		}
		synctest.Wait()
		cancel()
		if err := <-one; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		release <- struct{}{}
		for range 100 {
			if err := <-rest; err == nil || errors.Is(err, context.Canceled) {
				t.Fatalf("shared failure: %v", err)
			}
		}
		if calls != 1 {
			t.Errorf("got %d calls", calls)
		}
		go func() { _, err := cache.lookup(t.Context(), "deepseek", true); rest <- err }()
		synctest.Wait()
		cache.close()
		if err := <-rest; err == nil || !strings.Contains(err.Error(), "closed") || calls != 2 {
			t.Fatalf("after close: %v, calls=%d", err, calls)
		}
		close(release)
	})
}

func openParentForExternalChild(t *testing.T, ctx context.Context, source provider.AccessSource) *Application {
	t.Helper()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeChildTestAnswer(t, w, "done")
	}))
	server.Start()
	cfg := childTestConfig(t.TempDir(), canonicalApplicationTestRoot(t, t.TempDir()), "", true)
	cfg.Providers = map[string]ProviderConfig{
		"deepseek": {BaseURL: new(server.URL), Auth: new("none"), API: new("chat_completions")},
		"openai":   {BaseURL: new(server.URL), API: new("chat_completions")},
		"ollama":   {BaseURL: new(server.URL)},
	}
	cfg.AgentModels = []string{"openai/test", "ollama/test"}
	cfg.AccessSource = source
	application := openExternalApp(t, cfg)
	if _, err := application.Run(ctx, "parent", nil); err != nil {
		t.Fatal(err)
	}
	return application
}

func TestChildStartupDuringExternalAccessWait(t *testing.T) {
	for _, cancelStart := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelStart), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			store, source := accessOwner(t)
			if err := store.SetAPIKey(ctx, "openai", "child-key"); err != nil {
				t.Fatal(err)
			}
			started, release := make(chan struct{}), make(chan struct{})
			application := openParentForExternalChild(t, ctx, func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
				close(started)
				select {
				case <-release:
					return source(ctx, req)
				case <-ctx.Done():
					return provider.Access{}, ctx.Err()
				}
			})
			supervisor := application.state.children
			parent := application.SessionID()
			startCtx, stop := context.WithCancel(ctx)
			defer stop()
			var child *childAgent
			done := make(chan error, 1)
			go func() {
				var err error
				child, err = supervisor.start(startCtx, parent, "child", "openai/test")
				done <- err
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("child did not check access: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if cancelStart {
				stop()
				if err := <-done; !errors.Is(err, context.Canceled) || supervisor.HasChildren(parent) {
					t.Fatalf("canceled start: %v", err)
				}
				close(release)
				return
			}
			protected := filepath.Join(application.config.root, "new-private-file")
			changed := make(chan error, 1)
			go func() { changed <- application.ProtectPath(ctx, protected) }()
			select {
			case err := <-changed:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("child lookup blocked a permission change")
			}
			close(release)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			runChildTestTool(t, childTestTool(t, application), parent, childToolArgs{Action: "check", IDs: []string{child.metadata.AgentID}, Wait: "all"})
			state, err := child.runtime.State(ctx)
			if err != nil || state.Configured == nil || !slices.Contains(state.Configured.Environment.Scope.ProtectedPaths, protected) {
				t.Fatalf("child did not inherit current scope: %v", err)
			}
		})
	}
}

func TestExternalAccessDeadlineDiscardsLateReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		release := make(chan struct{})
		cache := newAccessCache(func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
			calls++
			if calls == 1 {
				<-release
			}
			return provider.NoAccess(req.Provider)
		}, &secretMasker{}, nil)
		defer cache.close()
		start := time.Now()
		for range 2 {
			_, err := cache.lookup(t.Context(), "ollama", false)
			if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, model.ErrInvalidRequest) {
				t.Fatalf("shared deadline: %v", err)
			}
		}
		synctest.Wait()
		if calls != 1 || time.Since(start) != 2*time.Minute {
			t.Fatalf("%d issues in %v", calls, time.Since(start))
		}
		close(release)
		synctest.Wait()
		if _, err := cache.lookup(t.Context(), "ollama", false); err != nil || calls != 2 {
			t.Fatalf("late result cached: %v calls=%d", err, calls)
		}
	})
}

func TestCloseCancelsChildWaitingForExternalAccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	application := openParentForExternalChild(t, ctx, func(ctx context.Context, req provider.AccessRequest) (provider.Access, error) {
		close(started)
		<-ctx.Done()
		return provider.Access{}, ctx.Err()
	})
	// Optional credentials are first requested during the run, after startup.
	child, err := application.state.children.start(ctx, application.SessionID(), "child", "ollama/test")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}
	if status := child.snapshot().RunStatus; status != agent.RunCancelled {
		t.Fatalf("child run status after close: %v", status)
	}
}

package app

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/internal/session"
	modelapi "github.com/levmv/skot/model"
)

func TestChildAgentToolIsOptInReadOnlyAndDurable(t *testing.T) {
	requests := make(chan childTestRequest, 8)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- decoded
		writeChildTestAnswer(t, writer, "answer: "+decoded.Prompt)
	}))
	t.Cleanup(server.Close)

	home, root := t.TempDir(), t.TempDir()
	config := childTestConfig(home, root, server.URL+"/v1", true)
	application, err := Open(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}

	standard, err := application.config.toolSets.Tools(application.config.tools, ToolSetDefault)
	if err != nil {
		t.Fatal(err)
	}
	if childTestHasTool(standard, "agent") {
		t.Fatal("agent tool leaked into the default tool set")
	}
	if _, err := application.Run(context.Background(), "parent", nil); err != nil {
		t.Fatal(err)
	}
	parentRequest := <-requests
	if !containsChildTestName(parentRequest.Tools, "agent") {
		t.Fatalf("parent tools = %v", parentRequest.Tools)
	}
	parentID := application.SessionID()
	tool := childTestTool(t, application)
	if tool.Spec.ParallelSafe {
		t.Fatal("agent actions must remain serial even though child runs are asynchronous")
	}

	started := runChildTestTool(t, tool, parentID, childToolArgs{Action: "start", Prompt: "first"})
	agentID := strings.Fields(started.Content.Text())[1]
	childRequest := <-requests
	for _, forbidden := range []string{"agent", "edit", "write", "bash", "job"} {
		if containsChildTestName(childRequest.Tools, forbidden) {
			t.Fatalf("read-only child received %q: %v", forbidden, childRequest.Tools)
		}
	}
	for _, required := range []string{"read", "ls", "grep", "glob"} {
		if !containsChildTestName(childRequest.Tools, required) {
			t.Fatalf("read-only child is missing %q: %v", required, childRequest.Tools)
		}
	}

	checked := runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{agentID}, Wait: "all"})
	if !strings.Contains(checked.Content.Text(), "answer: first") || len(checked.Details) != 1 {
		t.Fatalf("check output = %#v", checked)
	}
	if events := application.state.children.PendingEvents(parentID); len(events) != 1 || !strings.Contains(events[0].Content, "answer: first") {
		t.Fatalf("completion events = %#v", events)
	}
	application.state.children.ToolResultCommitted(modelapi.ToolResult{Details: checked.Details})
	if events := application.state.children.PendingEvents(parentID); len(events) != 0 {
		t.Fatalf("committed completion was offered again: %#v", events)
	}

	if err := application.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "agents", parentID, ".agent_interrupted.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	application, err = Open(context.Background(), childTestResumeConfig(home, root, server.URL+"/v1", parentID))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	tool = childTestTool(t, application)
	if _, err := application.Run(context.Background(), "resumed parent", nil); err != nil {
		t.Fatal(err)
	}
	resumedParentRequest := <-requests
	if !strings.Contains(resumedParentRequest.Boundary, "Child agent "+agentID+" completed") {
		t.Fatalf("resumed parent boundary = %q", resumedParentRequest.Boundary)
	}

	replayed := runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{agentID}})
	if !strings.Contains(replayed.Content.Text(), "answer: first") {
		t.Fatalf("replayed child = %q", replayed.Content.Text())
	}
	runChildTestTool(t, tool, parentID, childToolArgs{Action: "send", ID: agentID, Prompt: "second"})
	if request := <-requests; request.Prompt != "second" {
		t.Fatalf("follow-up prompt = %q", request.Prompt)
	}
	followedUp := runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{agentID}, Wait: "all"})
	if !strings.Contains(followedUp.Content.Text(), "answer: second") || !strings.Contains(followedUp.Content.Text(), "· 12 tokens") {
		t.Fatalf("follow-up result = %q", followedUp.Content.Text())
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}
	application, err = Open(context.Background(), childTestResumeConfig(home, root, server.URL+"/v1", parentID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Run(context.Background(), "parent after second resume", nil); err != nil {
		t.Fatal(err)
	}
	if request := <-requests; !strings.Contains(request.Boundary, "answer: second") || !strings.Contains(request.Boundary, "(12 tokens)") {
		t.Fatalf("second resumed parent boundary = %q", request.Boundary)
	}
	if count := childBoundaryRecordCount(t, application); count != 2 {
		t.Fatalf("parent boundary record count = %d, want 2", count)
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}
	if err := DeleteSession(t.Context(), home, parentID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(home, "sessions", parentID), filepath.Join(home, "agents", parentID)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("session state survived deletion: %s: %v", path, err)
		}
	}
}

func TestChildInstructionsCanObserveApplicationDuringFilesystemChange(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "instruction-loader-test-key")
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writeChildTestAnswer(t, writer, "done")
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	loading, release := make(chan struct{}), make(chan struct{})
	config := childTestConfig(t.TempDir(), canonicalApplicationTestRoot(t, t.TempDir()), server.URL+"/v1", false)
	config.SaveSession = true
	var application *Application
	loads := 0
	config.LoadInstructions = func(ctx context.Context, base string) (string, error) {
		loads++
		if loads > 1 {
			close(loading)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			// A host loader may inspect application state while assembling
			// the prompt, including when a child is starting.
			_ = application.CurrentScope()
			if running := application.RunningChildAgents(); len(running) != 0 {
				return "", fmt.Errorf("child visible before its run started: %v", running)
			}
		}
		return base, nil
	}
	var err error
	application, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Run(ctx, "parent", nil); err != nil {
		t.Fatal(err)
	}
	journal := application.state.session.journal
	tool, parentID := childTestTool(t, application), application.SessionID()
	started := make(chan error, 1)
	go func() {
		_, err := tool.Run(agent.WithToolSessionID(ctx, parentID), `{"action":"start","prompt":"child"}`)
		started <- err
	}()
	select {
	case <-loading:
	case err := <-started:
		t.Fatalf("child ended before loading instructions: %v", err)
	case <-ctx.Done():
		t.Fatal("child did not begin loading instructions")
	}
	protected := filepath.Join(config.Root, "private")
	changed := make(chan error, 1)
	go func() { changed <- application.ProtectPath(ctx, protected) }()
	// Wait for the parent snapshot so the policy update overlaps the loader.
	for {
		records, err := journal.Records(ctx)
		if err != nil {
			t.Fatal(err)
		}
		state, err := agent.Replay(records)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(state.Configured.Environment.Scope.ProtectedPaths, protected) {
			break
		}
		select {
		case err := <-changed:
			t.Fatalf("policy update ended before the child started: %v", err)
		case <-ctx.Done():
			t.Fatal("policy update did not reach the parent")
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	for _, done := range []<-chan error{started, changed} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("instruction loading and filesystem update blocked each other")
		}
	}
	t.Cleanup(func() { _ = application.Close() })
}

func TestChildAgentSupervisorRunsInParallelAndAppliesBackpressure(t *testing.T) {
	started := make(chan string, maxActiveChildren)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(decoded.Prompt, "parallel-") {
			started <- decoded.Prompt
			select {
			case <-release:
			case <-request.Context().Done():
				return
			}
		}
		writeChildTestAnswer(t, writer, "done: "+decoded.Prompt)
	}))
	t.Cleanup(server.Close)

	application, err := Open(context.Background(), childTestConfig(t.TempDir(), t.TempDir(), server.URL+"/v1", true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	parentID := application.SessionID()
	tool := childTestTool(t, application)
	launch := func(args childToolArgs) childSnapshot {
		t.Helper()
		output := runChildTestTool(t, tool, parentID, args)
		var snapshot childSnapshot
		if err := json.Unmarshal(output.Details[0].Data, &snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}

	// Continue the oldest agent last so run order differs from creation order.
	first := launch(childToolArgs{Action: "start", Prompt: "first"})
	runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", Wait: "all"})
	launches := make([]childSnapshot, maxActiveChildren)
	ids := make([]string, maxActiveChildren)
	for index := range launches {
		args := childToolArgs{Action: "start", Prompt: fmt.Sprintf("parallel-%d", index)}
		if index == maxActiveChildren-1 {
			args.Action, args.ID = "send", first.AgentID
		}
		launches[index] = launch(args)
		ids[index] = launches[index].AgentID
	}

	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	seen := make(map[string]struct{}, maxActiveChildren)
	for len(seen) != maxActiveChildren {
		select {
		case prompt := <-started:
			seen[prompt] = struct{}{}
		case <-deadline.C:
			t.Fatalf("only %d child requests started in parallel", len(seen))
		}
	}
	running := application.RunningChildAgents()
	if len(running) != len(launches) {
		t.Fatalf("running children = %v, want %d", running, len(launches))
	}
	for index, run := range running {
		want := launches[index]
		if run.AgentID != want.AgentID || run.Model != "deepseek/child-test" ||
			run.RunID == "" || run.RunID != want.RunID || run.StartedAt.IsZero() || !run.StartedAt.Equal(want.StartedAt) {
			t.Fatalf("running child %d = %+v, launch = %+v", index, run, want)
		}
	}
	if last := running[len(running)-1]; last.AgentID != first.AgentID || last.RunID == first.RunID {
		t.Fatalf("follow-up = %+v, first run = %+v", last, first)
	}
	if _, err := tool.Run(agent.WithToolSessionID(context.Background(), parentID), `{"action":"start","prompt":"overflow"}`); err == nil || !strings.Contains(err.Error(), "active child agent limit") {
		t.Fatalf("backpressure error = %v", err)
	}
	close(release)
	checked := runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: ids, Wait: "all"})
	if running := application.RunningChildAgents(); len(running) != 0 {
		t.Fatalf("still running after wait = %v", running)
	}
	for index := range maxActiveChildren {
		if !strings.Contains(checked.Content.Text(), fmt.Sprintf("done: parallel-%d", index)) {
			t.Fatalf("parallel results = %q", checked.Content.Text())
		}
	}
}

func TestChildAgentModelOverrideRequiresAllowlist(t *testing.T) {
	requests := make(chan childTestRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- decoded
		writeChildTestAnswer(t, writer, "done")
	}))
	t.Cleanup(server.Close)

	config := childTestConfig(t.TempDir(), t.TempDir(), server.URL+"/v1", true)
	config.AgentModels = []string{"openai/allowed"}
	application, err := Open(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	tool := childTestTool(t, application)
	parentID := application.SessionID()
	if _, err := tool.Run(agent.WithToolSessionID(context.Background(), parentID), `{"action":"start","prompt":"work","model":"openai/blocked"}`); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("model authority error = %v", err)
	}
	started := runChildTestTool(t, tool, parentID, childToolArgs{Action: "start", Prompt: "work", Model: "openai/allowed"})
	id := strings.Fields(started.Content.Text())[1]
	if request := <-requests; request.Model != "allowed" {
		t.Fatalf("child API model = %q", request.Model)
	}
	runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{id}, Wait: "all"})

	invalid := childTestConfig(t.TempDir(), t.TempDir(), server.URL+"/v1", true)
	invalid.AgentModels = []string{"unknown/value"}
	if opened, err := Open(context.Background(), invalid); err == nil {
		_ = opened.Close()
		t.Fatal("unsupported agent model provider was accepted")
	}
}

func TestExistingChildKeepsItsModelAfterParentSwitch(t *testing.T) {
	requests := make(chan childTestRequest, 3)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		requests <- decoded
		writeChildTestAnswer(t, writer, "done: "+decoded.Prompt)
	}))
	t.Cleanup(server.Close)

	application, err := Open(context.Background(), childTestConfig(t.TempDir(), t.TempDir(), server.URL+"/v1", true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	tool := childTestTool(t, application)
	parentID := application.SessionID()
	started := runChildTestTool(t, tool, parentID, childToolArgs{Action: "start", Prompt: "before switch"})
	childID := strings.Fields(started.Content.Text())[1]
	if request := <-requests; request.Model != "child-test" {
		t.Fatalf("initial child model = %q", request.Model)
	}
	runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{childID}, Wait: "all"})

	if err := application.SwitchModel(context.Background(), "deepseek/new-parent", "", ""); err != nil {
		t.Fatal(err)
	}
	runChildTestTool(t, tool, parentID, childToolArgs{Action: "send", ID: childID, Prompt: "after switch"})
	if request := <-requests; request.Model != "child-test" {
		t.Fatalf("continued child model = %q, want original model", request.Model)
	}
	runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{childID}, Wait: "all"})

	runChildTestTool(t, tool, parentID, childToolArgs{Action: "start", Prompt: "new child"})
	if request := <-requests; request.Model != "new-parent" {
		t.Fatalf("new child model = %q, want switched parent model", request.Model)
	}
}

func TestChildAgentFollowsParentSessionSwitches(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		writeChildTestAnswer(t, writer, "answer: "+decoded.Prompt)
	}))
	t.Cleanup(server.Close)

	application, err := Open(context.Background(), childTestConfig(t.TempDir(), t.TempDir(), server.URL+"/v1", true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if _, err := application.Run(context.Background(), "first parent", nil); err != nil {
		t.Fatal(err)
	}
	firstParentID := application.SessionID()
	tool := childTestTool(t, application)
	started := runChildTestTool(t, tool, firstParentID, childToolArgs{Action: "start", Prompt: "child work"})
	childID := strings.Fields(started.Content.Text())[1]
	runChildTestTool(t, tool, firstParentID, childToolArgs{Action: "check", IDs: []string{childID}, Wait: "all"})

	secondParentID, err := application.ClearSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if secondParentID == firstParentID {
		t.Fatal("clear reused the parent session ID")
	}
	if _, ok := application.ToolStatus(childID); ok {
		t.Fatal("child from the released parent remained in the active registry")
	}
	if _, err := application.ResumeSession(context.Background(), firstParentID); err != nil {
		t.Fatal(err)
	}
	replayed := runChildTestTool(t, tool, firstParentID, childToolArgs{Action: "check", IDs: []string{childID}})
	if !strings.Contains(replayed.Content.Text(), "answer: child work") {
		t.Fatalf("replayed child after parent resume = %q", replayed.Content.Text())
	}
	if _, ok := application.ToolStatus(childID); !ok {
		t.Fatal("resumed child is absent from application tool status")
	}

	sandbox := agent.ScopeSnapshot{Scope: "test", AddedPaths: []string{"/shared"}, ProtectedPaths: []string{"/private"}, Backend: "test"}
	if err := application.state.children.setScopeSnapshot(context.Background(), sandbox); err != nil {
		t.Fatal(err)
	}
	child := application.state.children.children[firstParentID][childID]
	state, err := child.runtime.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.Configured == nil || state.Configured.Environment.Scope.Scope != sandbox.Scope ||
		!slices.Equal(state.Configured.Environment.Scope.AddedPaths, sandbox.AddedPaths) ||
		!slices.Equal(state.Configured.Environment.Scope.ProtectedPaths, sandbox.ProtectedPaths) ||
		state.Configured.Environment.Scope.Backend != sandbox.Backend {
		t.Fatalf("child sandbox snapshot = %#v", state.Configured)
	}
}

func TestResumePreservesUnavailableChildWithoutChangingItsModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		writeChildTestAnswer(t, writer, "answer: "+decoded.Prompt)
	}))
	t.Cleanup(server.Close)

	home, root := t.TempDir(), t.TempDir()
	application, err := Open(context.Background(), childTestConfig(home, root, server.URL+"/v1", true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Run(context.Background(), "parent work", nil); err != nil {
		t.Fatal(err)
	}
	parentID := application.SessionID()
	tool := childTestTool(t, application)
	started := runChildTestTool(t, tool, parentID, childToolArgs{Action: "start", Prompt: "child work"})
	childID := strings.Fields(started.Content.Text())[1]
	runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{childID}, Wait: "all"})

	child := application.state.children.children[parentID][childID]
	appendApplicationRecord(t, child.journal, agent.RecordModelSelected, modelapi.ReplayContext{
		Backend: "legacy_messages.opencode-go", Provider: "opencode-go", Model: "minimax-m2.5", Epoch: "epoch-removed",
	})
	child.mu.Lock()
	metadata := child.metadata
	child.mu.Unlock()
	metadata.Model = "opencode-go/minimax-m2.5"
	metadata.ReasoningEffort = ""
	if err := writeChildMetadata(child.dir, metadata); err != nil {
		t.Fatal(err)
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}

	resumed, err := Open(context.Background(), childTestResumeConfig(home, root, server.URL+"/v1", parentID))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	tool = childTestTool(t, resumed)
	replayed := runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{childID}})
	if !strings.Contains(replayed.Content.Text(), "answer: child work") {
		t.Fatalf("restored child history = %q", replayed.Content.Text())
	}
	raw, err := json.Marshal(childToolArgs{Action: "send", ID: childID, Prompt: "continue"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = tool.Run(agent.WithToolSessionID(context.Background(), parentID), string(raw))
	if !errors.Is(err, agent.ErrModelUnavailable) || !strings.Contains(err.Error(), `model "opencode-go/minimax-m2.5" is unavailable`) {
		t.Fatalf("send unavailable child error = %v", err)
	}
	restored := resumed.state.children.children[parentID][childID]
	if restored == nil || restored.snapshot().Model != "opencode-go/minimax-m2.5" {
		t.Fatalf("restored child model = %#v", restored)
	}
}

func TestRestoreChildRunsPreservesResultsAcrossCompaction(t *testing.T) {
	journal, err := session.Open(filepath.Join(t.TempDir(), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	model := &childReplayModel{}
	runtime, err := newApplicationTestRuntime(agent.Config{
		Backend: model, Journal: journal, SessionID: "session_0123456789abcdef0123456789abcdef",
		Tools: []agent.Tool{{
			Spec: modelapi.ToolSpec{Name: "read", InputSchema: jsontext.Value(`{"type":"object"}`)},
			Run: func(context.Context, string) (agent.ToolOutput, error) {
				return agent.ToolOutput{Content: modelapi.TextContent("ok")}, nil
			},
		}},
	})
	if err != nil {
		t.Errorf("encode child answer: %v", err)
		return
	}
	result, err := runtime.Run(context.Background(), "inspect", nil)
	if !errors.Is(err, agent.ErrRunIncomplete) || result.Answer != "" {
		t.Fatalf("runtime result = %#v, %v", result, err)
	}
	if _, err := runtime.Run(context.Background(), "second "+strings.Repeat("x", 132*1024), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Compact(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Run(context.Background(), "third", nil); err != nil {
		t.Fatal(err)
	}
	records, err := journal.Records(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	state, err := agent.Replay(records)
	if err != nil {
		t.Fatal(err)
	}
	runs := restoreChildRuns(records, state.Blocks)
	if len(runs) != 3 || runs[0].Answer != "" || runs[0].Usage.TotalTokens != 12 || runs[0].Usage.ReasoningTokens != 5 ||
		runs[1].Usage.TotalTokens != 7 || runs[2].Usage.TotalTokens != 7+9 {
		t.Fatalf("replayed child runs = %#v", runs)
	}
	if reply := assistantReply([]modelapi.Item{{Kind: modelapi.ItemAssistantText, Text: "first"}, {Kind: modelapi.ItemAssistantText, Text: "second"}}); reply != "first\nsecond" {
		t.Fatalf("multi-part assistant reply = %q", reply)
	}
}

func TestSubtractModelUsageIncludesReasoningTokens(t *testing.T) {
	got := subtractModelUsage(
		modelapi.TokenCounts{InputTokens: 20, CachedInputTokens: 5, OutputTokens: 12, ReasoningTokens: 7, TotalTokens: 32},
		modelapi.TokenCounts{InputTokens: 8, CachedInputTokens: 2, OutputTokens: 5, ReasoningTokens: 3, TotalTokens: 13},
	)
	want := (modelapi.TokenCounts{InputTokens: 12, CachedInputTokens: 3, OutputTokens: 7, ReasoningTokens: 4, TotalTokens: 19})
	if got != want {
		t.Fatalf("usage delta = %#v, want %#v", got, want)
	}
}

func TestDelegatedChildCanReadAttachedSkillResources(t *testing.T) {
	home := canonicalApplicationTestRoot(t, t.TempDir())
	root := canonicalApplicationTestRoot(t, t.TempDir())
	manifest := writeApplicationSkill(t, filepath.Join(home, "skills"), "review", "Read reference.md before reviewing.\n", "")
	reference := filepath.Join(filepath.Dir(manifest), "reference.md")
	const contents = "Package-specific review procedure."
	if err := os.WriteFile(reference, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	readArguments, err := json.Marshal(map[string]string{"path": reference})
	if err != nil {
		t.Fatal(err)
	}
	childRead := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		if decoded.Prompt == "read attached resource" {
			if decoded.LastToolResult == "" {
				writeChildTestNamedToolCall(t, writer, "read", string(readArguments))
			} else {
				childRead <- decoded.LastToolResult
				writeChildTestAnswer(t, writer, "reviewed")
			}
			return
		}
		if decoded.LastToolResult == "" {
			writeChildTestToolCall(t, writer, `{"action":"start","prompt":"read attached resource"}`)
		} else {
			writeChildTestAnswer(t, writer, "delegated")
		}
	}))
	t.Cleanup(server.Close)
	config := childTestConfig(home, root, server.URL+"/v1", false)
	config.Scope = ScopeWorkspace
	application, err := Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if _, err := application.Run(t.Context(), "$review delegate the review", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-childRead:
		if !strings.Contains(result, contents) {
			t.Fatalf("child could not read the selected skill's resource: %s", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not finish reading the skill resource")
	}
}

func TestOneShotParentIsRetainedWhenItStartsChildAgent(t *testing.T) {
	childStarted := make(chan struct{}, 1)
	releaseChild := make(chan struct{})
	var mu sync.Mutex
	parentRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		if decoded.Prompt == "child work" {
			childStarted <- struct{}{}
			select {
			case <-releaseChild:
			case <-request.Context().Done():
				return
			}
			writeChildTestAnswer(t, writer, "child done")
			return
		}
		mu.Lock()
		parentRequests++
		requestNumber := parentRequests
		mu.Unlock()
		if requestNumber == 1 {
			writeChildTestToolCall(t, writer, `{"action":"start","prompt":"child work"}`)
			return
		}
		writeChildTestAnswer(t, writer, "delegated")
	}))
	t.Cleanup(server.Close)

	config := childTestConfig(t.TempDir(), t.TempDir(), server.URL+"/v1", false)
	application, err := Open(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	if application.SessionID() != "" {
		t.Fatal("one-shot session was resumable before delegation")
	}
	t.Cleanup(func() { _ = application.Close() })
	result, err := application.Run(context.Background(), "delegate", nil)
	if err != nil || result.Answer != "delegated" {
		t.Fatalf("parent result = %#v, %v", result, err)
	}
	if application.SessionID() == "" {
		t.Fatal("one-shot session was not retained after starting a child")
	}
	select {
	case <-childStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("child request did not start")
	}
	if running := application.RunningChildAgents(); len(running) != 1 {
		t.Fatalf("running children after parent returned = %v, want one", running)
	}
	close(releaseChild)
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRunningChildIsCancelledCleanlyAndCanContinueAfterResume(t *testing.T) {
	childStarted := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		decoded, err := decodeChildTestRequest(request.Body)
		if err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		if decoded.Prompt == "cancel child" {
			childStarted <- struct{}{}
			<-request.Context().Done()
			return
		}
		writeChildTestAnswer(t, writer, "answer: "+decoded.Prompt)
	}))
	t.Cleanup(server.Close)

	home, root := t.TempDir(), t.TempDir()
	config := childTestConfig(home, root, server.URL+"/v1", true)
	application, err := Open(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Run(context.Background(), "parent", nil); err != nil {
		t.Fatal(err)
	}
	parentID := application.SessionID()
	tool := childTestTool(t, application)
	started := runChildTestTool(t, tool, parentID, childToolArgs{Action: "start", Prompt: "cancel child"})
	agentID := strings.Fields(started.Content.Text())[1]
	select {
	case <-childStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("child request did not start")
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}

	application, err = Open(context.Background(), childTestResumeConfig(home, root, server.URL+"/v1", parentID))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	tool = childTestTool(t, application)
	cancelled := runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{agentID}})
	if !strings.Contains(cancelled.Content.Text(), string(agent.RunCancelled)) {
		t.Fatalf("cancelled child = %q", cancelled.Content.Text())
	}
	runChildTestTool(t, tool, parentID, childToolArgs{Action: "send", ID: agentID, Prompt: "continue child"})
	continued := runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{agentID}, Wait: "all"})
	if !strings.Contains(continued.Content.Text(), "answer: continue child") {
		t.Fatalf("continued child = %q", continued.Content.Text())
	}
	stopped := runChildTestTool(t, tool, parentID, childToolArgs{Action: "stop", ID: agentID})
	if !strings.Contains(stopped.Content.Text(), "stopped "+agentID) {
		t.Fatalf("stop output = %q", stopped.Content.Text())
	}
	if _, err := tool.Run(agent.WithToolSessionID(context.Background(), parentID), fmt.Sprintf(`{"action":"send","id":%q,"prompt":"too late"}`, agentID)); err == nil || !strings.Contains(err.Error(), "is stopped") {
		t.Fatalf("send after stop error = %v", err)
	}
	if err := application.Close(); err != nil {
		t.Fatal(err)
	}
	application, err = Open(context.Background(), childTestResumeConfig(home, root, server.URL+"/v1", parentID))
	if err != nil {
		t.Fatal(err)
	}
	tool = childTestTool(t, application)
	stoppedAfterResume := runChildTestTool(t, tool, parentID, childToolArgs{Action: "check", IDs: []string{agentID}})
	if !strings.Contains(stoppedAfterResume.Content.Text(), agentID+" stopped") {
		t.Fatalf("stopped child after resume = %q", stoppedAfterResume.Content.Text())
	}
	if _, err := tool.Run(agent.WithToolSessionID(context.Background(), parentID), fmt.Sprintf(`{"action":"send","id":%q,"prompt":"still too late"}`, agentID)); err == nil || !strings.Contains(err.Error(), "is stopped") {
		t.Fatalf("send after resumed stop error = %v", err)
	}
}

type childReplayModel struct{ calls int }

func (model *childReplayModel) Complete(_ context.Context, request modelapi.Request, _ func(modelapi.StreamEvent)) (modelapi.Response, error) {
	if len(request.Items) != 0 && strings.HasSuffix(request.Items[len(request.Items)-1].Text, "Output only the summary.") {
		return modelapi.Response{
			Items: []modelapi.Item{{Kind: modelapi.ItemAssistantText, Text: "summary"}},
			Usage: modelapi.Usage{Status: modelapi.UsagePartial, Tokens: modelapi.ReportedTokens{ReasoningTokens: new(4), TotalTokens: new(9)}},
		}, nil
	}
	model.calls++
	if model.calls == 1 {
		return modelapi.Response{
			Items: []modelapi.Item{
				{Kind: modelapi.ItemAssistantText, Text: "draft"},
				{Kind: modelapi.ItemToolCall, ToolCall: &modelapi.ToolCall{Name: "read", RawArguments: `{}`}},
			},
			Usage: modelapi.Usage{Status: modelapi.UsagePartial, Tokens: modelapi.ReportedTokens{ReasoningTokens: new(2), TotalTokens: new(5)}},
		}, nil
	}
	if model.calls == 2 {
		return modelapi.Response{
			StopReason: "refusal",
			Usage:      modelapi.Usage{Status: modelapi.UsagePartial, Tokens: modelapi.ReportedTokens{ReasoningTokens: new(3), TotalTokens: new(7)}},
		}, nil
	}
	return modelapi.Response{
		Items: []modelapi.Item{{Kind: modelapi.ItemAssistantText, Text: "done"}},
		Usage: modelapi.Usage{Status: modelapi.UsagePartial, Tokens: modelapi.ReportedTokens{ReasoningTokens: new(3), TotalTokens: new(7)}},
	}, nil
}

func childTestConfig(home, root, baseURL string, interactive bool) Config {
	return Config{
		Home: home, Root: root,
		ModelURI: "deepseek/child-test", ModelExplicit: true,
		BaseURL: baseURL, ContextWindow: 32 * 1024,
		ToolSet: "delegate", ToolSetExplicit: true, ToolSets: childTestToolSets(),
		Scope: ScopeMachine, ScopeExplicit: true, Interactive: interactive,
	}
}

func childTestResumeConfig(home, root, baseURL, parentID string) Config {
	config := childTestConfig(home, root, baseURL, true)
	config.Resume = true
	config.ResumePrefix = parentID
	return config
}

func childBoundaryRecordCount(t *testing.T, application *Application) int {
	t.Helper()
	application.mu.RLock()
	current := application.state.session
	application.mu.RUnlock()
	records, err := current.journal.Records(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, record := range records {
		if record.Kind == agent.RecordBoundaryEvent {
			count++
		}
	}
	return count
}

func childTestToolSets() map[string][]string {
	return map[string][]string{"delegate": {"read", "grep", "glob", "agent"}}
}

func childTestTool(t *testing.T, application *Application) agent.Tool {
	t.Helper()
	for _, tool := range application.config.tools {
		if tool.Spec.Name == "agent" {
			return tool
		}
	}
	t.Fatal("agent tool is absent")
	return agent.Tool{}
}

func runChildTestTool(t *testing.T, tool agent.Tool, parentID string, args childToolArgs) agent.ToolOutput {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	output, err := tool.Run(agent.WithToolSessionID(context.Background(), parentID), string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return output
}

type childTestRequest struct {
	Prompt         string
	Tools          []string
	Model          string
	Boundary       string
	LastToolResult string
}

func decodeChildTestRequest(body io.Reader) (childTestRequest, error) {
	var request struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.UnmarshalRead(body, &request); err != nil {
		return childTestRequest{}, err
	}
	decoded := childTestRequest{Model: request.Model}
	for _, message := range request.Messages {
		if message.Role == "user" {
			decoded.Prompt = message.Content
		} else if message.Role == "tool" {
			decoded.LastToolResult = message.Content
		} else if message.Role == "system" && strings.Contains(message.Content, "Child agent ") {
			decoded.Boundary += message.Content
		}
	}
	for _, tool := range request.Tools {
		decoded.Tools = append(decoded.Tools, tool.Function.Name)
	}
	sort.Strings(decoded.Tools)
	if decoded.Prompt == "" {
		return childTestRequest{}, fmt.Errorf("request has no user prompt")
	}
	return decoded, nil
}

func writeChildTestAnswer(t *testing.T, writer http.ResponseWriter, answer string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"index": 0, "delta": map[string]string{"content": answer}, "finish_reason": "stop",
		}},
	})
	if err != nil {
		t.Errorf("encode child tool call: %v", err)
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(writer, "data: %s\n\n", payload)
	_, _ = io.WriteString(writer, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12}}\n\n")
	_, _ = io.WriteString(writer, "data: [DONE]\n\n")
}

func writeChildTestToolCall(t *testing.T, writer http.ResponseWriter, arguments string) {
	t.Helper()
	writeChildTestNamedToolCall(t, writer, "agent", arguments)
}

func writeChildTestNamedToolCall(t *testing.T, writer http.ResponseWriter, name, arguments string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": "provider_agent_call", "type": "function",
				"function": map[string]string{"name": name, "arguments": arguments},
			}}},
			"finish_reason": "tool_calls",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(writer, "data: %s\n\n", payload)
	_, _ = io.WriteString(writer, "data: [DONE]\n\n")
}

func childTestHasTool(tools []agent.Tool, name string) bool {
	for _, tool := range tools {
		if tool.Spec.Name == name {
			return true
		}
	}
	return false
}

func containsChildTestName(values []string, name string) bool {
	return slices.Contains(values, name)
}

func (model *childReplayModel) ProjectModelItems(items []modelapi.Item) []modelapi.Item { return items }

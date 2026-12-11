package ui

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/levmv/skot/agent"
	modelapi "github.com/levmv/skot/model"
)

func TestClearCommandStartsCleanSessionAndInvalidatesTranscript(t *testing.T) {
	for _, working := range []bool{false, true} {
		name := "idle"
		if working {
			name = "working"
		}
		t.Run(name, func(t *testing.T) {
			fake := &fakeAgent{model: "deepseek/model", sessionID: "session_old", clearID: "session_new", queued: []agent.Input{{Text: "next"}}}
			model := testScreenModel(t, fake)
			model.addBlock(screenBlockUser, "old conversation")
			model.composer.history = []string{"old conversation"}
			model.composer.historyIndex = 1
			model.composer.setValue("/clear")
			turnCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if working {
				model.operation = activeOperation{kind: operationTurn, cancel: cancel}
			}

			model, cmd := model.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
			if working {
				if cmd != nil || turnCtx.Err() == nil || fake.sessionID != "session_old" {
					t.Fatal("clear did not cancel and wait for the old turn")
				}
				model, cmd = model.update(agentDoneMsg{err: context.Canceled})
			}
			if cmd == nil || fake.sessionID != "session_old" {
				t.Fatal("clear did not defer session replacement")
			}
			model, cmd = model.update(cmd())
			if cmd != nil || model.operation.kind != operationNone || len(fake.queued) != 0 {
				t.Fatalf("clear resumed old work: command=%v operation=%#v queue=%#v", cmd, model.operation, fake.queued)
			}
			if fake.sessionID != "session_new" || !model.renderer.invalidated || model.quitting {
				t.Fatalf("session=%q invalidated=%v quitting=%v", fake.sessionID, model.renderer.invalidated, model.quitting)
			}
			if !slices.Equal(model.composer.history, []string{"old conversation"}) || len(model.transcript.blocks) != 1 || model.transcript.blocks[0].text != "new session new" {
				t.Fatalf("history=%#v blocks=%#v", model.composer.history, model.transcript.blocks)
			}
			model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyUp})
			if model.composer.value() != "old conversation" {
				t.Fatalf("Up after /clear restored %q, want %q", model.composer.value(), "old conversation")
			}
			model.composer.reset()
			model.composer.resetHistoryCursor()
			model, _ = model.update(tea.PasteMsg{Content: "new task"})
			if model.composer.value() != "new task" {
				t.Fatal("new session did not accept input")
			}
		})
	}
}

type blockingClearAgent struct {
	Agent
	mu      sync.RWMutex
	started chan struct{}
	release chan struct{}
}

func (client *blockingClearAgent) ClearSession(context.Context) (string, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	close(client.started)
	<-client.release
	return "session_new", nil
}

func (client *blockingClearAgent) CurrentModel() string {
	client.mu.RLock()
	defer client.mu.RUnlock()
	return client.Agent.CurrentModel()
}

func (client *blockingClearAgent) SessionStatus() agent.SessionStatus {
	client.mu.RLock()
	defer client.mu.RUnlock()
	return client.Agent.SessionStatus()
}

func TestControlCForcesExitDuringSessionReplacement(t *testing.T) {
	model := testScreenModel(t, &fakeAgent{sessionID: "session_old"})
	client := &blockingClearAgent{Agent: model.agent, started: make(chan struct{}), release: make(chan struct{})}
	model.agent = client
	model.composer.setValue("/clear")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	program := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(nil), tea.WithOutput(io.Discard),
		tea.WithoutRenderer(), tea.WithoutSignalHandler())
	defer func() {
		close(client.release)
		program.Kill()
	}()
	type result struct {
		model tea.Model
		err   error
	}
	done := make(chan result, 1)
	go func() {
		final, err := program.Run()
		done <- result{model: final, err: err}
	}()
	go func() {
		program.Send(tea.KeyPressMsg{Code: tea.KeyEnter})
		select {
		case <-client.started:
		case <-ctx.Done():
			return
		}
		program.Send(turnTickMsg{})
		program.Send(tea.WindowSizeMsg{Width: 60, Height: 24})
		program.Send(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	}()
	select {
	case final := <-done:
		if final.err != nil {
			t.Fatal(final.err)
		}
		if !errors.Is(final.model.(screenModel).exitErr, context.Canceled) {
			t.Fatal("Ctrl+C did not interrupt session replacement")
		}
	case <-ctx.Done():
		t.Fatal("Ctrl+C kept waiting for session replacement")
	}
}

func TestResumePickerDefersSwitchAndLoadsSelectedHistoryBelowScrollback(t *testing.T) {
	now := time.Now()
	fake := &fakeAgent{
		model: "deepseek/current", sessionID: "session_current", resumeID: "session_resumed",
		resumeNotices: []string{"durable job job-corrupt is unobservable and was left untouched"},
		sessions: []SessionSummary{
			{ID: "session_current", Title: "Current work", UpdatedAt: now},
			{ID: "session_invalid", Error: "invalid journal record", UpdatedAt: now},
			{ID: "session_future", Error: "unsupported journal schema version", UpdatedAt: now},
			{ID: "session_resumed", Title: "Continue useful work", UpdatedAt: now.Add(-4 * time.Minute)},
		},
	}
	model := testScreenModel(t, fake)
	model.composer.setValue("/resume")
	model, cmd := model.submitInput()
	if cmd != nil || model.picker.kind != pickerSession || len(model.picker.items) != 1 {
		t.Fatalf("resume picker = %#v, cmd=%v", model.picker, cmd)
	}
	if model.picker.items[0].label != "Continue useful work" || model.picker.items[0].description != "4m ago" {
		t.Fatalf("picker item = %#v", model.picker.items[0])
	}

	model, cmd = model.handleKey(tea.KeyPressMsg{Text: "1", Code: '1', BaseCode: '1'})
	if cmd == nil || fake.resumeArg != "" {
		t.Fatalf("session switched before picker frame: arg=%q cmd=%v", fake.resumeArg, cmd)
	}
	fake.state = agent.State{Items: []modelapi.Item{
		{Kind: modelapi.ItemUserText, Text: "restored prompt"},
		{Kind: modelapi.ItemAssistantText, Text: "restored answer"},
	}}
	message := cmd()
	model, _ = model.update(message)
	if fake.resumeArg != "session_resumed" || !model.renderer.appendPending {
		t.Fatalf("resume arg=%q appendPending=%v", fake.resumeArg, model.renderer.appendPending)
	}
	texts := make([]string, 0, len(model.transcript.blocks))
	for _, block := range model.transcript.blocks {
		texts = append(texts, block.text)
	}
	joined := strings.Join(texts, "\n")
	if !strings.Contains(joined, "resumed session resumed") || !strings.Contains(joined, "resume warning: durable job job-corrupt is unobservable") || !strings.Contains(joined, "restored prompt") || !strings.Contains(joined, "restored answer") {
		t.Fatalf("resumed transcript = %q", joined)
	}
	if !slices.Equal(model.composer.history, []string{"/resume", "restored prompt"}) {
		t.Fatalf("resumed history = %#v", model.composer.history)
	}
}

func TestWorkspacePromptHistoryLoadsAfterLocalHistoryIsExhausted(t *testing.T) {
	fake := &fakeAgent{recentInputs: []string{"earlier one", "shared prompt", "earlier two"}}
	model := testScreenModel(t, fake)
	startup := model.Init()()
	if batch, ok := startup.(tea.BatchMsg); ok {
		for _, cmd := range batch {
			model, _ = model.update(cmd())
		}
	} else {
		model, _ = model.update(startup)
	}
	if len(model.composer.history) != 0 {
		t.Fatal("startup loaded workspace history")
	}
	model.composer.remember("shared prompt")
	model.composer.remember("current prompt")

	up := tea.KeyPressMsg{Code: tea.KeyUp}
	for _, want := range []string{"current prompt", "shared prompt"} {
		var cmd tea.Cmd
		model, cmd = model.handleKey(up)
		if got := model.composer.value(); cmd != nil || got != want {
			t.Fatalf("local Up = %q with command %v, want %q without a command", got, cmd != nil, want)
		}
	}

	model, load := model.handleKey(up)
	if load == nil {
		t.Fatal("Up beyond local history did not request workspace history")
	}
	updated, repeated := model.Update(up)
	if repeated != nil {
		t.Fatal("repeated Up started another request")
	}
	updated, _ = updated.Update(load())
	model = updated.(screenModel)
	want := []string{"earlier one", "earlier two", "shared prompt", "current prompt"}
	if !slices.Equal(model.composer.history, want) || model.composer.value() != "earlier two" {
		t.Fatalf("loaded history = %#v, editor = %q", model.composer.history, model.composer.value())
	}
	model, _ = model.handleKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if got := model.composer.value(); got != "shared prompt" {
		t.Fatalf("Down after recall = %q, want oldest local prompt", got)
	}
}

func TestWorkspacePromptHistoryKeepsDraftEditedDuringLookup(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input tea.Msg
		draft string
	}{
		{name: "key", input: tea.KeyPressMsg{Code: 'x', Text: "x"}, draft: "x"},
		{name: "paste", input: tea.PasteMsg{Content: "draft"}, draft: "draft"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := testScreenModel(t, &fakeAgent{recentInputs: []string{"earlier prompt"}})
			updated, load := model.Update(tea.KeyPressMsg{Code: tea.KeyUp})
			if load == nil {
				t.Fatal("Up with empty history did not request workspace history")
			}
			updated, _ = updated.Update(tc.input)
			updated, _ = updated.Update(load())
			if got := updated.(screenModel).composer.value(); got != tc.draft {
				t.Fatalf("draft after lookup = %q, want %q", got, tc.draft)
			}
			updated, _ = updated.Update(editorCtrlKey('p'))
			if got := updated.(screenModel).composer.value(); got != "earlier prompt" {
				t.Fatalf("Ctrl-P after lookup = %q, want the earlier prompt", got)
			}
			updated, _ = updated.Update(editorCtrlKey('n'))
			if got := updated.(screenModel).composer.value(); got != tc.draft {
				t.Fatalf("draft after recall = %q, want %q", got, tc.draft)
			}
		})
	}
}

func TestWorkspacePromptHistoryDoesNotRetryEmptyLookup(t *testing.T) {
	model := testScreenModel(t, &fakeAgent{})
	updated, load := model.Update(editorCtrlKey('p'))
	if load == nil {
		t.Fatal("Ctrl-P with empty history did not request workspace history")
	}
	updated, _ = updated.Update(load())
	if _, retry := updated.Update(tea.KeyPressMsg{Code: tea.KeyUp}); retry != nil {
		t.Fatal("Up requested workspace history again after finding no prompts")
	}
}

func TestWorkspacePromptHistorySkipsRecallWhenAsyncPromptTakesComposer(t *testing.T) {
	fake := &fakeAgent{
		recentInputs: []string{"earlier prompt"},
		addErr:       errors.New("/nope is already inside the workspace"),
	}
	model := testScreenModel(t, fake)
	model.operation = activeOperation{kind: operationTurn}
	model.openPathPrompt(addedDirectoryRow)
	model.composer.setValue("nope")
	model, addCmd := model.submitInput()
	if addCmd == nil {
		t.Fatal("path submission did not start an async change")
	}

	updated, load := model.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if load == nil {
		t.Fatal("Up with empty history did not request workspace history")
	}
	updated, _ = updated.Update(addCmd())
	updated, _ = updated.Update(load())
	model = updated.(screenModel)
	if model.pathPrompt != addedDirectoryRow || model.composer.value() != "nope" {
		t.Fatalf("refused path prompt was clobbered: prompt=%d value=%q", model.pathPrompt, model.composer.value())
	}

	updated, _ = model.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	updated, _ = updated.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	updated, retry := updated.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	model = updated.(screenModel)
	if retry != nil || model.composer.value() != "earlier prompt" {
		t.Fatalf("Up after returning to composer = %q (cmd=%v), want %q", model.composer.value(), retry != nil, "earlier prompt")
	}
}

func TestDirectResumeReportsFailureWithoutReplacingTranscript(t *testing.T) {
	fake := &fakeAgent{model: "deepseek/model", resumeErr: context.Canceled}
	model := testScreenModel(t, fake)
	before := len(model.transcript.blocks)
	model.composer.setValue("/resume missing")
	model, cmd := model.submitInput()
	if cmd == nil {
		t.Fatal("direct resume did not schedule a switch")
	}
	model, _ = model.update(cmd())
	if model.renderer.appendPending || len(model.transcript.blocks) != before+1 || !strings.Contains(model.transcript.blocks[len(model.transcript.blocks)-1].text, "context canceled") {
		t.Fatalf("failed resume state: append=%v blocks=%#v", model.renderer.appendPending, model.transcript.blocks)
	}
}

package session

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/model"
)

func TestRecentInputsScansWorkspaceJournalsInOrderAndDeduplicates(t *testing.T) {
	home := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(workspace, alias); err != nil {
		t.Fatal(err)
	}

	olderID := createHistorySession(t, home, workspace, []string{"oldest", "shared", "middle"})
	newerID := createHistorySession(t, home, workspace, []string{"recent", "shared", "!git status"})
	currentID := createHistorySession(t, home, workspace, []string{"current session"})
	otherID := createHistorySession(t, home, t.TempDir(), []string{"other workspace"})

	// Include a large tool result containing the token "run_input_added" and an
	// incomplete trailing line so streaming skips both safely.
	newerPath := filepath.Join(home, "sessions", newerID, journalName)
	newerStore, err := OpenManaged(home, newerID)
	if err != nil {
		t.Fatal(err)
	}
	appendCatalogRecord(t, newerStore, agent.RecordToolResult, agent.ToolResultRecord{
		RunID: "run",
		Result: model.ToolResult{
			CallID:  "call",
			Content: model.TextContent(`"run_input_added"` + strings.Repeat("x", recentInputReadBufferBytes+1024)),
		},
	})
	appendCatalogRecord(t, newerStore, agent.RecordRunInputAdded, agent.RunInputAddedRecord{
		RunID: "run", Text: "after huge tool output",
	})
	if err := newerStore.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(newerPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newerPath, append(raw, []byte(`{"sequence":99,"kind":"run_input_added","data":{"text":"unterminated"}}`)...), 0o600); err != nil {
		t.Fatal(err)
	}

	// Corrupt session in the same directory must be skipped rather than failing.
	corruptID := "session_0123456789abcdef0123456789abcdef"
	corruptDir := filepath.Join(home, "sessions", corruptID)
	if err := os.MkdirAll(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, journalName), []byte("{corrupt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for offset, id := range []string{olderID, otherID, newerID, currentID, corruptID} {
		updated := base.Add(time.Duration(offset) * time.Hour)
		if err := os.Chtimes(filepath.Join(home, "sessions", id, journalName), updated, updated); err != nil {
			t.Fatal(err)
		}
	}

	got, err := RecentInputs(context.Background(), home, alias, currentID, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"oldest", "middle", "recent", "shared", "!git status", "after huge tool output"}
	if !slices.Equal(got, want) {
		t.Fatalf("RecentInputs() = %#v, want %#v", got, want)
	}

	limited, err := RecentInputs(context.Background(), home, alias, currentID, 3)
	if err != nil {
		t.Fatal(err)
	}
	wantLimited := []string{"shared", "!git status", "after huge tool output"}
	if !slices.Equal(limited, wantLimited) {
		t.Fatalf("RecentInputs(limit=3) = %#v, want %#v", limited, wantLimited)
	}
}

func TestRecentInputsMergesInterleavedSessionsBeforeLimiting(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	a := createHistorySession(t, home, workspace, []string{"A1"})
	createHistorySession(t, home, workspace, []string{"B1", "shared"})
	s, err := OpenManaged(home, a)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"shared", "A2"} {
		appendCatalogRecord(t, s, agent.RecordRunInputAdded, agent.RunInputAddedRecord{RunID: "run", Text: text})
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := RecentInputs(t.Context(), home, workspace, "", 3)
	if want := []string{"B1", "shared", "A2"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("RecentInputs = %q, %v; want %q", got, err, want)
	}
}

func TestRecentInputsIgnoresOwnedSessionsUntilRetained(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	id := createHistorySession(t, home, workspace, []string{"previous input"})
	s, err := OpenManaged(home, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := RecentInputs(t.Context(), home, workspace, "", 10); err != nil || len(got) != 0 {
		t.Fatalf("history with active owner = %q, %v", got, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := RecentInputs(t.Context(), home, workspace, "", 10); err != nil || !slices.Equal(got, []string{"previous input"}) {
		t.Fatalf("history after close = %q, %v", got, err)
	}
}

func TestRecentInputsHandlesOversizedRunInputRecord(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	store, id, err := Create(home)
	if err != nil {
		t.Fatal(err)
	}
	appendCatalogRecord(t, store, agent.RecordSessionStarted, agent.SessionStartedRecord{
		SchemaVersion: agent.JournalSchemaVersion, SessionID: id, Workspace: workspace,
	})
	appendCatalogRecord(t, store, agent.RecordRunInputAdded, agent.RunInputAddedRecord{
		RunID: "run",
		Text:  "prompt with big skill",
		Instructions: []agent.Instruction{{
			Name: "big-skill",
			Text: strings.Repeat("a", recentInputReadBufferBytes+4096),
		}},
	})
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := RecentInputs(context.Background(), home, workspace, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"prompt with big skill"}) {
		t.Fatalf("RecentInputs() = %#v", got)
	}
}

func createHistorySession(t *testing.T, home, workspace string, inputs []string) string {
	t.Helper()
	store, id, err := Create(home)
	if err != nil {
		t.Fatal(err)
	}
	appendCatalogRecord(t, store, agent.RecordSessionStarted, agent.SessionStartedRecord{
		SchemaVersion: agent.JournalSchemaVersion, SessionID: id, Workspace: workspace,
	})
	for _, input := range inputs {
		appendCatalogRecord(t, store, agent.RecordRunInputAdded, agent.RunInputAddedRecord{
			RunID: "run", Text: input,
		})
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return id
}

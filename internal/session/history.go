package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/internal/filelock"
	"github.com/levmv/skot/internal/privatefs"
)

const (
	recentInputReadBufferBytes = 64 << 10
	maxRecentInputHeaderBytes  = 128 << 10
	maxRecentInputRecordBytes  = 2 << 20
	maxRecentInputSessions     = 8
	maxRecentInputProbes       = 64
)

var runInputKindToken = []byte(`"` + agent.RecordRunInputAdded + `"`)

// RecentInputs returns up to limit distinct prompts from recently updated,
// closed sessions in workspace, oldest to newest by input time. Unreadable
// journals and oversized or incomplete records do not prevent recall.
func RecentInputs(ctx context.Context, home, workspace, excludeID string, limit int) ([]string, error) {
	if limit <= 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	workspace = canonicalWorkspace(workspace)
	if workspace == "" {
		return nil, nil
	}
	dir := filepath.Join(home, "sessions")
	if err := privatefs.InspectDirectory(dir, "sessions directory"); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sessions: %w", err)
	}
	if len(entries) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	type candidate struct {
		id      string
		updated time.Time
	}
	var candidates []candidate
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := entry.Name()
		if !entry.IsDir() || !IsFullID(id) || id == excludeID {
			continue
		}
		info, err := root.Lstat(filepath.Join("sessions", id, journalName))
		if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			candidates = append(candidates, candidate{id, info.ModTime()})
		}
	}
	// ReadDir's name order breaks ties. mtime prioritizes journals; it does
	// not order prompts in overlapping sessions.
	slices.SortStableFunc(candidates, func(a, b candidate) int { return b.updated.Compare(a.updated) })
	candidates = candidates[:min(len(candidates), maxRecentInputProbes)]
	history := recentInputs{limit: limit}
	buf := make([]byte, recentInputReadBufferBytes)
	matched := 0
	for _, c := range candidates {
		if ctx.Err() != nil || matched >= maxRecentInputSessions {
			break
		}
		if history.readSession(ctx, home, c.id, workspace, buf) {
			matched++
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	inputs := make([]string, len(history.entries))
	for i, entry := range history.entries {
		inputs[i] = entry.text
	}
	return inputs, nil
}

type recentInput struct {
	at   time.Time
	text string
}

type recentInputs struct {
	limit   int
	entries []recentInput // at most limit, oldest first, unique by text
}

// readSession reports whether the journal belongs to this workspace and counts
// toward the scan budget. Never acquire a lock just to preload history.
func (h *recentInputs) readSession(ctx context.Context, home, id, workspace string, buf []byte) bool {
	file, err := openManagedJournal(home, id, os.O_RDONLY)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	// A one-shot may discard its journal before releasing ownership. A reader
	// that opened it just before unlink must not import it after unlock either.
	if locked, err := filelock.Locked(file); err != nil || locked || sameJournal(file, file.Name()) != nil {
		return false
	}
	header := bufio.NewScanner(io.NewSectionReader(file, 0, info.Size()))
	header.Buffer(buf[:4096:4096], maxRecentInputHeaderBytes)
	header.Split(completeJournalLines)
	if !header.Scan() || !matchesSessionWorkspace(header.Bytes(), id, workspace) {
		return false
	}

	// A pair of newlines delimits a complete record. Track offsets, not a
	// growing buffer: even a multi-megabyte tool result can be skipped intact.
	first := int64(len(header.Bytes())) // newline ending the session header
	lineEnd := int64(-1)                // ignore an unterminated suffix
	for end := info.Size(); end > first && ctx.Err() == nil; {
		start := max(first, end-int64(len(buf)))
		block := buf[:end-start]
		if _, err := file.ReadAt(block, start); err != nil {
			break
		}
		for before := len(block); before > 0; {
			i := bytes.LastIndexByte(block[:before], '\n')
			if i < 0 {
				break
			}
			pos := start + int64(i)
			if !h.considerLine(file, pos+1, lineEnd, block[i+1:]) {
				return true
			}
			lineEnd, before = pos, i
		}
		end = start
	}
	return true
}

// considerLine returns false once older records in this journal cannot make
// the cut. Small non-input records (usually run_finished) can prove that too.
func (h *recentInputs) considerLine(file *os.File, start, end int64, fragment []byte) bool {
	size := end - start
	if size <= 0 || size > maxRecentInputRecordBytes {
		return true
	}
	full := len(h.entries) == h.limit
	// Store writes kind before data. Avoid decoding tool output or even
	// fetching the rest of a split line when its prefix already rules it out.
	const prefixBytes = 256
	prefixLen := min(size, prefixBytes)
	if int64(len(fragment)) >= prefixLen && !(full && size <= prefixBytes) && !bytes.Contains(fragment[:prefixLen], runInputKindToken) {
		return true
	}
	var line []byte
	if size <= int64(len(fragment)) {
		line = fragment[:size]
	} else {
		line = make([]byte, size)
		if _, err := file.ReadAt(line, start); err != nil {
			return true
		}
	}
	var row struct {
		Time time.Time        `json:"time"`
		Kind agent.RecordKind `json:"kind"`
		Data struct {
			Text string `json:"text"`
		} `json:"data"`
	}
	if json.Unmarshal(line, &row) != nil || row.Time.IsZero() {
		return true
	}
	if full && !row.Time.After(h.entries[0].at) {
		return false
	}
	if row.Kind != agent.RecordRunInputAdded || strings.TrimSpace(row.Data.Text) == "" {
		return true
	}
	i := slices.IndexFunc(h.entries, func(e recentInput) bool { return e.text == row.Data.Text })
	if i >= 0 {
		if !row.Time.After(h.entries[i].at) {
			return true
		}
		h.entries = slices.Delete(h.entries, i, i+1)
	} else if full {
		h.entries = slices.Delete(h.entries, 0, 1)
	}
	i, _ = slices.BinarySearchFunc(h.entries, row.Time, func(e recentInput, at time.Time) int { return e.at.Compare(at) })
	h.entries = slices.Insert(h.entries, i, recentInput{row.Time, row.Data.Text})
	return true
}

func matchesSessionWorkspace(header []byte, id, workspace string) bool {
	var record agent.Record
	if json.Unmarshal(header, &record) != nil || record.Sequence != 1 || record.Kind != agent.RecordSessionStarted {
		return false
	}
	var started agent.SessionStartedRecord
	if json.Unmarshal(record.Data, &started) != nil || started.SessionID != id || started.SchemaVersion != agent.JournalSchemaVersion {
		return false
	}
	resolved, err := journalWorkspace(started.Workspace)
	return err == nil && resolved == workspace
}

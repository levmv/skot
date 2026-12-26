package app

import (
	"errors"
	"fmt"
	"strings"

	"github.com/levmv/skot/internal/session"
	"github.com/levmv/skot/model"
	workspacetools "github.com/levmv/skot/tools"
)

type openResources struct {
	external  *accessCache
	network   networkClients
	processes *workspacetools.ProcessManager
	children  *childSupervisor
	session   *liveSession
}

func (resources *openResources) fail(cause error) (*Application, error) {
	defer resources.network.close()
	resources.external.close()
	var cleanupErr error
	if resources.children != nil {
		cleanupErr = errors.Join(cleanupErr, resources.children.Close())
	}
	if resources.processes != nil {
		cleanupErr = errors.Join(cleanupErr, resources.processes.Close())
	}
	if resources.session != nil {
		cleanupErr = errors.Join(cleanupErr, resources.session.close())
	}
	return nil, errors.Join(cause, cleanupErr)
}

type openedSession struct {
	journal     sessionJournal
	id          string
	managed     bool
	provisional bool
	memory      bool
}

// openInitialSession returns no journal or ownership flags on error, so callers
// may discard the accompanying openedSession without registering cleanup.
func openInitialSession(config Config, home, root string, memory bool) (openedSession, error) {
	var opened openedSession
	journalPath := strings.TrimSpace(config.JournalPath)
	var err error
	switch {
	case journalPath != "":
		opened.journal, err = session.Open(journalPath)
	case config.Resume:
		var summary session.Summary
		summary, err = session.Resolve(home, root, config.ResumePrefix)
		if err == nil {
			opened.id = summary.ID
			opened.journal, err = session.OpenManaged(home, opened.id)
			opened.managed = err == nil
		} else {
			err = model.MarkInvalidRequest(err)
		}
	case config.Interactive || config.SaveSession:
		opened.journal, opened.id, err = session.Create(home)
		opened.managed = err == nil
	case memory:
		opened.journal, opened.id, err = session.CreateMemory()
		opened.provisional = err == nil
		opened.memory = err == nil
	default:
		opened.journal, opened.id, err = session.Create(home)
		opened.managed = err == nil
		opened.provisional = err == nil
	}
	if err != nil {
		return opened, fmt.Errorf("open session: %w", err)
	}
	return opened, nil
}

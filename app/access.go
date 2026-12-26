package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/levmv/skot/internal/access"
	"github.com/levmv/skot/internal/codexauth"
	"github.com/levmv/skot/internal/modelconfig"
	"github.com/levmv/skot/model"
	"github.com/levmv/skot/provider"
)

var errExternalCredentials = errors.New("provider credentials are managed externally")

// A pending entry is shared even if the source fails. Removing it allows the
// next operation to try again while existing waiters still see the same result.
type accessEntry struct {
	wait      <-chan struct{}
	auth      access.Authorization
	refreshAt time.Time
	err       error
}

type accessCache struct {
	mu        sync.Mutex
	entries   map[string]*accessEntry
	accountID string
	source    provider.AccessSource
	lifetime  context.Context
	cancel    context.CancelFunc
	masker    *secretMasker
	// Clear old quotas before publishing the lookup result to any caller.
	// This runs under mu, so callers must release Application.mu before lookup.
	invalidateQuota func()
}

func newAccessCache(source provider.AccessSource, masker *secretMasker, invalidateQuota func()) *accessCache {
	lifetime, cancel := context.WithCancel(context.Background())
	return &accessCache{
		entries: make(map[string]*accessEntry), source: source,
		lifetime: lifetime, cancel: cancel, masker: masker, invalidateQuota: invalidateQuota,
	}
}

func (cache *accessCache) close() {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.cancel()
	clear(cache.entries)
}

func (cache *accessCache) lookup(ctx context.Context, name string, required bool) (access.Authorization, error) {
	if err := ctx.Err(); err != nil {
		return access.Authorization{}, err
	}
	cache.mu.Lock()
	if cache.lifetime.Err() != nil {
		cache.mu.Unlock()
		return access.Authorization{}, access.ErrClosed
	}
	entry := cache.entries[name]
	if entry == nil || !entry.refreshAt.IsZero() && !time.Now().Before(entry.refreshAt) {
		// The shared deadline is independent of every individual caller.
		call, finish := context.WithTimeout(cache.lifetime, 2*time.Minute)
		entry = &accessEntry{wait: call.Done()}
		cache.entries[name] = entry
		go func() {
			defer finish()
			cache.resolve(call, name, entry)
		}()
	}
	if wait := entry.wait; wait != nil {
		cache.mu.Unlock()
		select {
		case <-ctx.Done():
			return access.Authorization{}, ctx.Err()
		case <-wait:
		}
		cache.mu.Lock()
	}
	auth, err, pending := entry.auth, entry.err, entry.wait != nil
	cache.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return access.Authorization{}, err
	}
	if cache.lifetime.Err() != nil {
		return access.Authorization{}, access.ErrClosed
	}
	if err != nil {
		return access.Authorization{}, err
	}
	// A source can still be unwinding after the shared deadline. Keep the
	// pending entry until it returns, without waiting past the deadline.
	if pending || !auth.ExpiresAt.IsZero() && !time.Now().Before(auth.ExpiresAt) {
		return access.Authorization{}, fmt.Errorf("%w for %s", access.ErrSource, name)
	}
	if auth.Token == "" && required {
		return access.Authorization{}, model.MarkInvalidRequest(fmt.Errorf("external access source has no credentials for %s", name))
	}
	return auth, nil
}

func (cache *accessCache) resolve(ctx context.Context, name string, entry *accessEntry) {
	var result provider.Access
	err := ctx.Err()
	start := time.Now()
	if err == nil {
		result, err = cache.source(ctx, provider.AccessRequest{Provider: name})
	}

	cache.mu.Lock()
	defer cache.mu.Unlock()
	entry.wait = nil
	var auth access.Authorization
	if err == nil {
		auth, err = modelconfig.Access(result).ForProvider(name, start)
	}
	if err != nil || ctx.Err() != nil {
		// Source errors and their unwrap chains can contain credentials.
		delete(cache.entries, name)
		entry.err = fmt.Errorf("%w for %s", access.ErrSource, name)
		return
	}
	cache.masker.Add(auth.Token)
	if name == codexauth.Provider {
		changed := auth.Token != "" && cache.accountID != "" && cache.accountID != auth.AccountID
		if (auth.Token == "" || changed) && cache.invalidateQuota != nil {
			cache.invalidateQuota()
		}
		if changed {
			delete(cache.entries, name)
			entry.err = fmt.Errorf("%w for %s: account changed", access.ErrSource, name)
			return
		}
		if cache.accountID == "" {
			cache.accountID = auth.AccountID
		}
	}
	entry.auth = auth
	if !auth.ExpiresAt.IsZero() {
		entry.refreshAt = auth.ExpiresAt.Add(-min(time.Minute, time.Until(auth.ExpiresAt)/2))
	}
}

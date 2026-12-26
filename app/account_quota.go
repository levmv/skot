package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"time"

	"github.com/levmv/skot/internal/codexauth"
	"github.com/levmv/skot/internal/modelconfig"
)

const (
	accountQuotaRefreshInterval = time.Minute
	accountQuotaMaxAge          = 5 * time.Minute
	accountQuotaTimeout         = 15 * time.Second
)

// Account metadata stays outside the agent journal. The credential fingerprint
// also detects another Skot process replacing the login; tokens are not cached.
type accountQuotaCache struct {
	value      AccountQuotas
	credential [sha256.Size]byte
	attempted  time.Time
	generation uint64
}

// AccountQuota returns the weekly allowance for the selected provider.
func (application *Application) AccountQuota() AccountQuota {
	return application.AccountQuotas().Weekly
}

// AccountQuotas returns fresh allowances for the selected provider, if known.
// It never performs I/O and is safe while a refresh or model request is running.
func (application *Application) AccountQuotas() AccountQuotas {
	provider, _, _ := modelconfig.ParseURI(application.CurrentModel())
	if provider != codexauth.Provider {
		return AccountQuotas{}
	}
	application.mu.RLock()
	quotas := application.state.accountQuota.value
	application.mu.RUnlock()
	now := time.Now()
	return AccountQuotas{FiveHour: quotas.FiveHour.fresh(now), Weekly: quotas.Weekly.fresh(now)}
}

func (quota AccountQuota) fresh(now time.Time) AccountQuota {
	if quota.Window <= 0 || quota.ObservedAt.IsZero() || now.Before(quota.ObservedAt) ||
		now.Sub(quota.ObservedAt) >= accountQuotaMaxAge || !now.Before(quota.ResetsAt) {
		return AccountQuota{}
	}
	return quota
}

// RefreshAccountQuota performs best-effort account I/O. Frontends call it in
// the background; attempts are rate-limited and concurrent refreshes coalesce.
// A failed refresh leaves the last observation usable until it expires.
func (application *Application) RefreshAccountQuota(ctx context.Context) error {
	return application.refreshAccountQuota(ctx, application.config.network.service)
}

func (application *Application) refreshAccountQuota(ctx context.Context, client *http.Client) error {
	if !application.quotaRefreshMu.TryLock() {
		return nil
	}
	defer application.quotaRefreshMu.Unlock()
	model := application.CurrentModel()
	provider, _, _ := modelconfig.ParseURI(model)
	if provider != codexauth.Provider {
		return nil
	}
	external := application.config.external
	var credential [sha256.Size]byte
	if external == nil {
		tokens, err := modelconfig.StoredCodexTokens(application.config.settings)
		if err != nil || !tokens.Valid() {
			application.invalidateAccountQuota()
			return err
		}
		credential = sha256.Sum256([]byte(tokens.AccessToken))
	}
	now := time.Now()
	application.mu.Lock()
	cache := &application.state.accountQuota
	if external == nil && cache.credential != credential {
		*cache = accountQuotaCache{credential: credential, generation: cache.generation + 1}
	}
	if now.Sub(cache.attempted) < accountQuotaRefreshInterval {
		application.mu.Unlock()
		return nil
	}
	cache.attempted = now
	generation := cache.generation
	application.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, accountQuotaTimeout)
	defer cancel()
	authorizer := modelconfig.CodexAuthorizer{
		Store: application.config.settings, ModelURI: model, Client: client, Masker: application.config.masker,
	}
	if external != nil {
		authorizer.External = external.lookup
	}
	quota, usedCredential, err := readCodexAccountQuota(ctx, authorizer)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New(application.config.masker.Redact(err.Error()))
	}
	if external == nil {
		// Refresh may have rotated the token. A different login or logout while the
		// request was running makes its result obsolete, even if HTTP succeeded.
		current, err := modelconfig.StoredCodexTokens(application.config.settings)
		if err != nil || !current.Valid() || sha256.Sum256([]byte(current.AccessToken)) != usedCredential {
			return err
		}
	}
	application.mu.Lock()
	defer application.mu.Unlock()
	if application.state.session != nil && application.state.accountQuota.generation == generation {
		application.state.accountQuota.value = quota
		if external == nil {
			application.state.accountQuota.credential = usedCredential
		}
	}
	return nil
}

func (application *Application) invalidateAccountQuota() {
	application.mu.Lock()
	defer application.mu.Unlock()
	application.state.accountQuota = accountQuotaCache{generation: application.state.accountQuota.generation + 1}
}

// External access stays tied to the same account through bearer token rotation.
// Discard stale observations without allowing another immediate refresh.
func (application *Application) clearExternalQuota() {
	application.mu.Lock()
	defer application.mu.Unlock()
	cache := &application.state.accountQuota
	cache.value = AccountQuotas{}
	cache.generation++
}

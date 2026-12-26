// Package access connects external authorization with request and retry policy.
package access

import (
	"context"
	"errors"
	"time"
)

// ErrSource identifies a failed lookup, distinct from a missing credential
// or a provider failure. Retrying a model request must not repeat the lookup.
var ErrSource = errors.New("external access source failed")

// ErrClosed ends the whole operation, including any remaining web services.
var ErrClosed = errors.New("application is closed")

// Authorization contains only the material needed to make a request.
// An empty token means the owner confirmed that no credential is available.
type Authorization struct {
	Token     string
	AccountID string
	Residency string
	ExpiresAt time.Time
}

type Lookup func(ctx context.Context, provider string, required bool) (Authorization, error)

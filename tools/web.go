package tools

import (
	"net/http"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/internal/webtools"
)

// WebCredentialLookup returns the current token for one web provider. Tools
// call it at execution time, so a successful login does not leave stale
// credentials captured in long-lived closures.
type WebCredentialLookup func(provider string) (string, error)

// NewWebTools returns the stable known web catalog. Keenable keeps web_search
// available without credentials; configured credentials are read at execution
// time so login changes take effect without rebuilding the catalog.
func NewWebTools(credential WebCredentialLookup) []agent.Tool {
	return NewWebToolsWithHTTPClient(credential, nil)
}

// NewWebToolsWithHTTPClient borrows client for web service requests. Nil uses
// the default client. Direct page fetching retains its built-in transport.
func NewWebToolsWithHTTPClient(credential WebCredentialLookup, client *http.Client) []agent.Tool {
	return webtools.New(credential, client)
}

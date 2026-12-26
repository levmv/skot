package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/internal/toolpolicy"
	"github.com/levmv/skot/provider"
	"github.com/levmv/skot/skills"
	workspacetools "github.com/levmv/skot/tools"
)

const (
	// DefaultModelURI is Skot's product default when no CLI, environment, or
	// persisted selection overrides it.
	DefaultModelURI = "deepseek/deepseek-flash"

	ToolSetDefault  = toolpolicy.ToolSetDefault
	ToolSetEdit     = toolpolicy.ToolSetEdit
	ToolSetReadOnly = toolpolicy.ToolSetReadOnly
	ToolSetNone     = toolpolicy.ToolSetNone

	ScopeWorkspace = workspacetools.ScopeWorkspace
	ScopeMachine   = workspacetools.ScopeMachine

	// Defaults bound one logical model request, not a full agent run. A new
	// budget starts after every successful model response.
	DefaultRetryBudget       = 30 * time.Minute
	DefaultStreamIdleTimeout = 5 * time.Minute
)

// ProviderConfig adds or partially overrides a named provider and its models.
type ProviderConfig = provider.ProviderConfig

// ModelConfig contains optional per-model overrides.
type ModelConfig = provider.ModelConfig

// Config describes one concrete Skot application instance. Explicit flags
// distinguish CLI/env choices from values that may be restored from settings.
type Config struct {
	// Providers adds to models.json's providers, overriding only specified fields.
	Providers map[string]ProviderConfig
	// AccessSource exclusively supplies model and web service credentials.
	// Skot skips local logins and environment keys, sharing one in-memory cache
	// across sessions and child agents. Reopen to pick up manual changes to
	// keys or permissions. OAuth tokens refresh on demand. The caller owns the source.
	AccessSource provider.AccessSource
	// Version identifies the host application build. VCS provenance is obtained
	// from Go build information when available.
	Version                 string
	Home                    string
	Root                    string
	ModelURI                string
	ReasoningEffort         string
	ModelAPI                string
	ModelExplicit           bool
	ReasoningEffortExplicit bool
	BaseURL                 string
	ContextWindow           int
	RetryBudget             time.Duration
	StreamIdleTimeout       time.Duration
	// MaxToolIterations bounds completed model-to-tool cycles in one run. Zero
	// disables the fuse in interactive sessions and uses
	// agent.DefaultMaxToolIterations for non-interactive runs and child agents.
	// A positive value or -1 (unlimited) applies to both main and child runs.
	MaxToolIterations int
	SystemPrompt      string
	// ProxyURL overrides config.json's proxy for model requests, authentication,
	// account metadata, and web services. Empty uses config.json, then proxy
	// environment variables. NO_PROXY and loopback bypasses still apply.
	// Direct page fetching always uses its own transport.
	ProxyURL string
	// LoadInstructions receives the current system and project instructions as
	// its base and returns the complete system prompt. It runs before a new or
	// resumed session first runs and after each compaction. Ordinary turns reuse
	// the result. Reading State or the catalog does not invoke it. Child sessions
	// may call it concurrently.
	LoadInstructions func(ctx context.Context, base string) (string, error)
	// SystemPromptExplicit affects an empty SystemPrompt: false selects the
	// built-in and project instructions, while true omits both and supplies an
	// empty base to LoadInstructions.
	SystemPromptExplicit bool
	// ToolsFile is a strict JSON catalog of executable-backed tools. Empty uses
	// tools.json in Home; a missing file is an empty catalog.
	ToolsFile string
	// SkillSources selects local skill directories in precedence order. Nil uses
	// .agents/skills under Root, then skills under Home; an empty slice disables
	// discovery.
	SkillSources []skills.Source
	// ConfigureTools receives the complete standard catalog and returns the
	// complete catalog to expose through tool sets. It may add, remove, replace,
	// or modify any tool. Open validates and takes an owned copy of the result;
	// returning nil deliberately selects an empty catalog. Resources captured
	// by added or replacement tools remain owned by the caller. A newly added
	// tool is model-visible only when a tool set also names it.
	ConfigureTools func([]agent.Tool) ([]agent.Tool, error)
	// ToolSets adds named exact tool lists and completely replaces built-in
	// tool sets with the same case-insensitive name. Values from Config override
	// definitions loaded from the settings file.
	ToolSets        map[string][]string
	ToolSet         string
	ToolSetExplicit bool
	// AgentModels adds model URIs which the opt-in agent tool may select for a
	// child. Omitting a model always inherits the parent's current selection.
	AgentModels   []string
	Scope         string
	ScopeExplicit bool
	// AddedPaths extends workspace scope with model-accessible directories.
	// Relative paths are resolved from Root.
	AddedPaths []string
	// ProtectedPaths adds model-inaccessible paths to those loaded from
	// config.json. Relative paths are resolved from Root.
	ProtectedPaths []string
	JournalPath    string
	Resume         bool
	// ResumePrefix accepts an ID prefix in Root, or a full session ID. With a
	// full ID and no Root, Open uses the session's saved workspace. An explicit
	// Root must match. Empty resumes the latest session in Root.
	ResumePrefix string
	SaveSession  bool
	// Interactive selects frontend-oriented lifecycle policy: credentials may
	// be supplied after startup and required background work is not awaited by
	// Run. By default it also loads and saves shared interactive preferences.
	Interactive bool
	// DisableInteractivePreferences ignores interactive.json and keeps runtime
	// preference changes local to this Application. Useful for frontends that
	// manage several independent sessions or persist their own preferences.
	DisableInteractivePreferences bool
}

type ProviderStatus struct {
	Name          string
	Source        string
	Environment   string // Name of the API key environment variable, if any.
	Description   string
	CredentialURL string
	ToolService   bool
	BrowserLogin  bool
}

// AccountQuota describes an observed account allowance, shared across sessions.
// Window zero means that no current allowance is available.
type AccountQuota struct {
	RemainingPercent float64
	Window           time.Duration
	ResetsAt         time.Time
	ObservedAt       time.Time
}

// AccountQuotas holds the account-wide windows. Either can be unavailable.
type AccountQuotas struct {
	FiveHour AccountQuota
	Weekly   AccountQuota
}

// ModelChoice is one locally known route presented to frontends. Unavailable
// choices are descriptive only and must not appear as ordinary selections.
type ModelChoice struct {
	URI      string
	Name     string
	Protocol string
	// ProtocolExplicit marks a route whose protocol the user chose, because
	// this build does not describe it. It is a fact the user owns and can act
	// on, unlike the reviewed protocol of a declared route.
	ProtocolExplicit       bool
	ContextWindow          int
	ContextWindowEstimated bool
	ReasoningEfforts       []string
	SavedEffort            string // May no longer appear in ReasoningEfforts.
	Unavailable            bool
	UnavailableReason      string
}

// ChildAgentRun describes an active child agent run. A follow-up keeps the
// same AgentID and gets a new RunID.
type ChildAgentRun struct {
	AgentID   string
	RunID     string
	Model     string
	StartedAt time.Time
}

type SessionSummary struct {
	ID        string
	Workspace string
	Title     string
	UpdatedAt time.Time
	// Locked observes journal ownership, not whether a model is running.
	// It can become stale immediately; opening a session arbitrates ownership.
	// On Linux, sessions opened by older Skot versions may appear unlocked
	// until reopened with a version supporting passive ownership queries.
	Locked bool
	// Error describes unreadable or invalid catalog metadata. Other fields may
	// be incomplete. An empty Error does not validate the full session history.
	Error string
}

type SessionSnapshot struct {
	Summary SessionSummary
	State   agent.State
}

// PreferenceNotPersistedError reports a live configuration value whose
// interactive preference could not be saved. Frontends should refresh
// from the live Application state and present the error as a partial-success
// notice rather than pretending the runtime change failed.
type PreferenceNotPersistedError struct {
	Setting string
	Err     error
}

func (failure *PreferenceNotPersistedError) Error() string {
	return fmt.Sprintf("%s is active for this session but was not saved: %v", failure.Setting, failure.Err)
}

func (failure *PreferenceNotPersistedError) Unwrap() error { return failure.Err }

func IsPreferenceNotPersisted(err error) bool {
	_, ok := errors.AsType[*PreferenceNotPersistedError](err)
	return ok
}

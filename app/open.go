package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/internal/modelconfig"
	"github.com/levmv/skot/internal/session"
	"github.com/levmv/skot/internal/state"
	"github.com/levmv/skot/internal/toolpolicy"
	"github.com/levmv/skot/model"
	workspacetools "github.com/levmv/skot/tools"
)

// Open assembles one concrete Skot application. It owns all returned session,
// process, and temporary resources until Application.Close.
func Open(ctx context.Context, config Config) (*Application, error) {
	build := currentBuildSnapshot(config.Version)
	if config.RetryBudget < 0 {
		return nil, model.MarkInvalidRequest(errors.New("retry budget cannot be negative"))
	}
	if config.StreamIdleTimeout < 0 {
		return nil, model.MarkInvalidRequest(errors.New("stream idle timeout cannot be negative"))
	}
	if config.MaxToolIterations < -1 {
		return nil, model.MarkInvalidRequest(errors.New("max tool iterations must be positive or -1 for unlimited"))
	}
	if config.ContextWindow < 0 {
		return nil, model.MarkInvalidRequest(errors.New("model context window cannot be negative"))
	}
	requestedMaxToolIterations := config.MaxToolIterations
	config.RetryBudget = effectiveRetryBudget(config.RetryBudget)
	config.StreamIdleTimeout = effectiveStreamIdleTimeout(config.StreamIdleTimeout)
	config.MaxToolIterations = effectiveMaxToolIterations(requestedMaxToolIterations, config.Interactive)
	childMaxToolIterations := effectiveChildMaxToolIterations(requestedMaxToolIterations)
	if config.Resume && strings.TrimSpace(config.JournalPath) != "" {
		return nil, model.MarkInvalidRequest(errors.New("resume cannot be combined with a journal path"))
	}
	if config.Resume && config.SaveSession {
		return nil, model.MarkInvalidRequest(errors.New("resume cannot be combined with save session"))
	}
	modelAPIOverride, err := modelconfig.ParseAPI(config.ModelAPI)
	if err != nil {
		return nil, model.MarkInvalidRequest(err)
	}
	home, err := state.ResolveHome(config.Home)
	if err != nil {
		return nil, err
	}
	config.Home = home
	if config.Resume && session.IsFullID(strings.TrimSpace(config.ResumePrefix)) {
		// Resolve the saved root before binding instructions, filesystem access,
		// tools, or workspace preferences. An explicit root must still match.
		summary, err := session.Resolve(home, config.Root, config.ResumePrefix)
		if err != nil {
			return nil, model.MarkInvalidRequest(fmt.Errorf("resolve session: %w", err))
		}
		if strings.TrimSpace(config.Root) == "" {
			config.Root = summary.Workspace
		}
	}
	settingsStore, err := state.Open(home)
	if err != nil {
		return nil, fmt.Errorf("initialize Skot data: %w", err)
	}
	settings, err := settingsStore.Settings()
	if err != nil {
		return nil, fmt.Errorf("load settings: %w", err)
	}
	providers, err := state.ReadModelProviders(home)
	if err != nil {
		return nil, model.MarkInvalidRequest(err)
	}
	registry, err := modelconfig.NewRegistry(providers, config.Providers)
	if err != nil {
		return nil, model.MarkInvalidRequest(fmt.Errorf("configure providers: %w", err))
	}
	if strings.TrimSpace(config.ProxyURL) == "" {
		config.ProxyURL = settings.Proxy
	}
	network, err := newNetworkClients(config.ProxyURL)
	if err != nil {
		return nil, model.MarkInvalidRequest(err)
	}
	root, err := workspacetools.ResolveWorkspaceRoot(config.Root)
	if err != nil {
		return nil, model.MarkInvalidRequest(fmt.Errorf("initialize workspace: %w", err))
	}
	var notices []string
	theme := state.ThemeAuto
	displayProfile := state.DisplayCompact
	var interactiveStore *state.InteractiveStore
	var workspaceSettings state.WorkspaceSettings
	var lastModel state.ModelPreference
	workspaceToolSet := false
	if config.Interactive && !config.DisableInteractivePreferences {
		legacyKeys, err := settingsStore.LegacyInteractiveKeys()
		if err != nil {
			return nil, fmt.Errorf("inspect legacy settings: %w", err)
		}
		if len(legacyKeys) != 0 {
			notices = append(notices, "config.json contains ignored legacy interactive settings: "+strings.Join(legacyKeys, ", ")+"; remove them and choose the preferences again")
		}
		interactiveStore, err = state.OpenInteractive(home, root)
		if err != nil {
			return nil, fmt.Errorf("initialize interactive state: %w", err)
		}
		interactiveSettings, err := interactiveStore.Settings()
		if err != nil {
			return nil, fmt.Errorf("load interactive state: %w", err)
		}
		notices = append(notices, interactiveSettings.Notices...)
		if interactiveSettings.Theme != "" {
			theme = interactiveSettings.Theme
		}
		if interactiveSettings.Display != "" {
			displayProfile = interactiveSettings.Display
		}
		workspaceSettings = interactiveSettings.Workspace
		lastModel = interactiveSettings.LastModel()
		if !config.ToolSetExplicit && workspaceSettings.ToolSet != "" {
			config.ToolSet = workspaceSettings.ToolSet
			workspaceToolSet = true
		}
		if !config.ScopeExplicit && workspaceSettings.Scope != "" {
			config.Scope = workspaceSettings.Scope
		}
	}
	notices = append(notices, homePermissionNotices(home, interactiveStore != nil)...)
	if strings.TrimSpace(config.ModelURI) == "" {
		config.ModelURI = DefaultModelURI
	}
	scope, err := workspacetools.NormalizeScope(config.Scope)
	if err != nil {
		return nil, model.MarkInvalidRequest(err)
	}
	config.Scope = string(scope)

	layers, pathNotices, err := resolveFilesystemLayers(root, config.AddedPaths, config.ProtectedPaths, settings.ProtectedPaths, workspaceSettings)
	if err != nil {
		return nil, model.MarkInvalidRequest(err)
	}
	notices = append(notices, pathNotices...)

	masker := newSecretMasker(settingsStore, registry)
	security := newSecurityState(scope, layers.additions.Paths(), layers.protection.Paths())
	access, err := workspacetools.NewFilesystemAccess(root, security.Scope, layers.additions, layers.protection)
	if err != nil {
		return nil, model.MarkInvalidRequest(fmt.Errorf("initialize filesystem policy: %w", err))
	}
	catalog, _, err := workspacetools.NewWorkspaceToolsWithAccess(access)
	if err != nil {
		return nil, model.MarkInvalidRequest(fmt.Errorf("initialize workspace tools: %w", err))
	}
	instructions, err := loadEffectiveInstructions(config.SystemPrompt, config.SystemPromptExplicit, root, layers.protection)
	if err != nil {
		return nil, model.MarkInvalidRequest(fmt.Errorf("load project instructions: %w", err))
	}
	processes, err := workspacetools.NewProcessManagerWithAccess(access, home, "")
	if err != nil {
		return nil, model.MarkInvalidRequest(fmt.Errorf("initialize process tools: %w", err))
	}
	resources := &openResources{processes: processes, network: network}
	processes.HideModelEnvironment(registry.CredentialEnvironmentNames()...)
	children, err := newChildSupervisor(home, registry, settings.AgentModels, config.AgentModels)
	if err != nil {
		return resources.fail(model.MarkInvalidRequest(err))
	}
	resources.children = children
	catalog = append(catalog, children.tool())
	// Derive this from platform and layout rather than the current scope so a
	// runtime scope switch does not silently change the active tool set.
	builtInOptions := toolpolicy.BuiltInOptions{
		DefaultIncludesLS: landlockProtectedPathsNeedBuiltInLS(workspacetools.BoundaryBackend(), layers.protection.Paths()),
	}
	builtCatalog, err := buildToolCatalog(config, settings, settingsStore, catalog, processes, builtInOptions, network.service)
	if err != nil {
		return resources.fail(model.MarkInvalidRequest(err))
	}
	catalog = builtCatalog.tools
	toolSets := builtCatalog.toolSets
	selectedToolSet, err := toolSets.Normalize(config.ToolSet)
	if err != nil && workspaceToolSet {
		notices = append(notices, fmt.Sprintf("invalid workspace tool_set %q for %s; ignored", config.ToolSet, root))
		selectedToolSet, err = toolSets.Normalize(ToolSetDefault)
	}
	if err != nil {
		return resources.fail(model.MarkInvalidRequest(err))
	}
	config.ToolSet = selectedToolSet
	if config.Interactive || toolSetNeedsProcessBoundary(toolSets, builtCatalog.programDeclarations, config.ToolSet) {
		toolHome := ""
		if security.Scope == workspacetools.ScopeWorkspace {
			toolHome, err = processes.ToolHome()
			if err != nil {
				return resources.fail(model.MarkInvalidRequest(err))
			}
		}
		security = buildProcessSecurityState(ctx, security, root, toolHome)
		if err := validateSecurity(security); err != nil {
			return resources.fail(model.MarkInvalidRequest(err))
		}
	}
	catalog, programSnapshots, err := bindProgramToolsForSet(
		catalog, toolSets, config.ToolSet, builtCatalog.programDeclarations,
		builtCatalog.programToolsFile, processes,
	)
	if err != nil {
		return resources.fail(model.MarkInvalidRequest(err))
	}

	memorySession := freshHeadlessMemorySession(config, toolSets)
	opened, err := openInitialSession(config, home, root, memorySession)
	if err != nil {
		return resources.fail(err)
	}
	managedID := ""
	if opened.managed {
		managedID = opened.id
	}
	resources.session = newLiveSession(managedID, nil, opened.journal, opened.managed)
	resources.session.provisional = opened.provisional
	resources.session.memory = opened.memory
	currentSession := resources.session
	journal := opened.journal
	sessionID := opened.id
	sessionState, _, err := agent.Reconcile(ctx, journal)
	if err != nil {
		return resources.fail(fmt.Errorf("reconcile session: %w", err))
	}
	runtimeSessionID := sessionID
	var resumedState *agent.State
	if runtimeSessionID == "" || config.Resume {
		resumedState = &sessionState
		if runtimeSessionID == "" {
			runtimeSessionID = sessionState.SessionID
		}
	}
	sessionModelSelected := false
	if !config.ModelExplicit {
		if resumedState != nil && resumedState.Selection.Model != "" {
			config.ModelURI = resumedState.Selection.Provider + "/" + resumedState.Selection.Model
			sessionModelSelected = true
			if !config.ReasoningEffortExplicit {
				config.ReasoningEffort = resumedState.Selection.ReasoningEffort
			}
		}
	}
	modelSelectionAPI := ""
	selectionContext := 0
	if !sessionModelSelected {
		rememberedAPI, rememberedContextWindow, rememberedNotices := applyRememberedModelPreference(&config, workspaceSettings, lastModel, root, modelAPIOverride, registry)
		modelSelectionAPI = rememberedAPI
		selectionContext = rememberedContextWindow
		notices = append(notices, rememberedNotices...)
	}
	var knownModel *model.Info
	if resumedState != nil {
		if modelInfo, ok := restoredModelInfo(*resumedState, config.ModelURI); ok {
			knownModel = &modelInfo
		}
	}
	application := &Application{
		config: applicationConfig{
			modelRegistry:            registry,
			settings:                 settingsStore,
			interactive:              interactiveStore,
			tools:                    append([]agent.Tool(nil), catalog...),
			programDeclarations:      append([]workspacetools.ProgramTool(nil), builtCatalog.programDeclarations...),
			programToolsFile:         builtCatalog.programToolsFile,
			applicationBuild:         build,
			toolSets:                 toolSets,
			systemPrompt:             config.SystemPrompt,
			loadInstructions:         config.LoadInstructions,
			systemPromptExplicit:     config.SystemPromptExplicit,
			root:                     root,
			home:                     home,
			skillSources:             slices.Clone(config.SkillSources),
			invocationAddedPaths:     layers.invocationAdded,
			invocationProtectedPaths: layers.invocationProtected,
			settingsProtectedPaths:   layers.settingsProtected,
			baseURL:                  config.BaseURL,
			modelAPI:                 modelAPIOverride,
			contextWindow:            config.ContextWindow,
			metadataLookup:           network.contextWindow,
			network:                  network,
			retryBudget:              config.RetryBudget,
			streamIdleTimeout:        config.StreamIdleTimeout,
			maxToolIterations:        config.MaxToolIterations,
			masker:                   masker,
			awaitRequiredJobs:        !config.Interactive,
		},
		state: applicationState{
			session:                 currentSession,
			processes:               processes,
			children:                children,
			toolSet:                 config.ToolSet,
			theme:                   theme,
			displayProfile:          displayProfile,
			security:                security,
			additions:               layers.additions,
			protection:              layers.protection,
			workspaceAddedPaths:     layers.workspaceAdded,
			workspaceProtectedPaths: layers.workspaceProtected,
			startupNotices:          notices,
		},
	}
	builder := runtimeBuilder{
		modelRegistry:     registry,
		baseURL:           config.BaseURL,
		modelAPI:          modelAPIOverride,
		contextWindow:     config.ContextWindow,
		credentials:       settingsStore,
		masker:            masker,
		metadataLookup:    network.contextWindow,
		httpClient:        network.model,
		tools:             catalog,
		programTools:      programSnapshots,
		applicationBuild:  build,
		toolSets:          toolSets,
		toolSet:           config.ToolSet,
		processes:         processes,
		workspace:         root,
		requestPolicy:     modelRequestPolicy(config.RetryBudget, config.StreamIdleTimeout),
		maxToolIterations: config.MaxToolIterations,
		loadInstructions:  application.loadSystemInstructions,
		scope:             security.snapshot(),
		awaitRequiredJobs: !config.Interactive,
		sanitize:          masker.Redact,

		authorizeReadOnlyPaths: application.authorizeSkillPaths,
	}
	buildParams := runtimeBuildParams{
		journal:           journal,
		sessionID:         runtimeSessionID,
		modelURI:          config.ModelURI,
		reasoningEffort:   config.ReasoningEffort,
		modelSelectionAPI: modelSelectionAPI,
		selectionContext:  selectionContext,
		instructions:      instructions,
		modelOptions: modelconfig.BackendOptions{
			RequireCredential: !config.Interactive,
		},
		resumedState: resumedState,
		knownModel:   knownModel,
	}
	modelInfo, backend, err := builder.resolveRestored(ctx, buildParams)
	if err != nil {
		return resources.fail(err)
	}
	config.ReasoningEffort = modelInfo.ReasoningEffort
	childBuilder := builder
	childBuilder.maxToolIterations = childMaxToolIterations
	if err := children.configure(childBuilder, instructions, config.ModelURI, config.ReasoningEffort,
		buildParams.selectionAPI(), buildParams.selectionContextWindow()); err != nil {
		return resources.fail(model.MarkInvalidRequest(err))
	}
	if err := children.Preload(ctx, runtimeSessionID); err != nil {
		return resources.fail(fmt.Errorf("load child agents: %w", err))
	}
	builder.externalWork = applicationExternalWork{
		processes: processExternalWork{processes: processes, await: !config.Interactive}, agents: children,
	}
	runtime, err := builder.newRuntime(buildParams, modelInfo, backend)
	if err != nil {
		return resources.fail(err)
	}
	if err := processes.AttachSession(runtimeSessionID); err != nil {
		return resources.fail(fmt.Errorf("attach durable jobs: %w", err))
	}
	notices = append(notices, processes.AttachSessionNotices(runtimeSessionID)...)
	currentSession.runtime = runtime
	application.state.startupNotices = notices
	return application, nil
}

// applyRememberedModelPreference resolves the interactive model fallback. A
// workspace record is a deliberate choice for that workspace and wins; the
// shared last selection only fills in for a workspace which has never made one.
func applyRememberedModelPreference(config *Config, workspace state.WorkspaceSettings, last state.ModelPreference, root string, api modelconfig.API, registry *modelconfig.Registry) (string, int, []string) {
	if config.ModelExplicit {
		return "", 0, nil
	}
	if strings.TrimSpace(workspace.Model) != "" {
		preference := state.ModelPreference{
			Model: workspace.Model, ReasoningEffort: workspace.ReasoningEffort, ModelAPI: workspace.ModelAPI,
			ContextWindow: workspace.ContextWindow,
		}
		return applyModelPreference(config, preference, "workspace", root, api, registry)
	}
	return applyModelPreference(config, last, "remembered", "", api, registry)
}

// kind and root name the invalid value in a notice: a workspace preference is
// reported with the path whose record must be corrected.
func applyModelPreference(config *Config, preference state.ModelPreference, kind, root string, api modelconfig.API, registry *modelconfig.Registry) (string, int, []string) {
	if strings.TrimSpace(preference.Model) == "" {
		return "", 0, nil
	}
	location := ""
	if root != "" {
		location = " for " + root
	}
	effort := config.ReasoningEffort
	if !config.ReasoningEffortExplicit && preference.ReasoningEffort != nil {
		effort = *preference.ReasoningEffort
	}
	selectionAPI := string(registry.SelectionAPI(preference.Model, preference.ModelAPI))
	selectionContextWindow := registry.SelectionContextWindow(preference.Model, preference.ContextWindow)
	if config.ReasoningEffortExplicit {
		config.ModelURI = preference.Model
		return selectionAPI, selectionContextWindow, nil
	}
	overrides := modelconfig.Overrides{
		Registry: registry,
		BaseURL:  config.BaseURL, API: api, ContextWindow: config.ContextWindow,
	}.WithSelection(preference.Model, selectionAPI, selectionContextWindow)
	_, err := modelconfig.Resolve(preference.Model, effort, overrides, modelconfig.Enrichment{})
	if err == nil {
		config.ModelURI = preference.Model
		config.ReasoningEffort = effort
		return selectionAPI, selectionContextWindow, nil
	}
	// A remembered effort the route rejects must not disqualify the model itself.
	if preference.ReasoningEffort != nil {
		if _, fallbackErr := modelconfig.Resolve(preference.Model, "", overrides, modelconfig.Enrichment{}); fallbackErr == nil {
			config.ModelURI = preference.Model
			config.ReasoningEffort = ""
			return selectionAPI, selectionContextWindow, []string{fmt.Sprintf("invalid %s reasoning_effort %q%s; ignored: %v", kind, effort, location, err)}
		}
	}
	return "", 0, []string{fmt.Sprintf("invalid %s model preference %q%s; ignored: %v", kind, preference.Model, location, err)}
}

func modelRequestPolicy(retryBudget, streamIdleTimeout time.Duration) agent.ModelRequestPolicy {
	return agent.ModelRequestPolicy{
		MaxAttempts:       -1,
		RetryBudget:       retryBudget,
		BaseDelay:         time.Second,
		MaxDelay:          time.Minute,
		StreamIdleTimeout: streamIdleTimeout,
	}
}

func effectiveRetryBudget(value time.Duration) time.Duration {
	if value > 0 {
		return value
	}
	return DefaultRetryBudget
}

func effectiveMaxToolIterations(value int, interactive bool) int {
	if value != 0 {
		return value
	}
	if interactive {
		return -1
	}
	return agent.DefaultMaxToolIterations
}

func effectiveChildMaxToolIterations(value int) int {
	if value != 0 {
		return value
	}
	return agent.DefaultMaxToolIterations
}

func effectiveStreamIdleTimeout(value time.Duration) time.Duration {
	if value > 0 {
		return value
	}
	return DefaultStreamIdleTimeout
}

func (application *Application) Root() string {
	return application.config.root
}

func (application *Application) StartupNotices() []string {
	application.mu.RLock()
	defer application.mu.RUnlock()
	return append([]string(nil), application.state.startupNotices...)
}

func (application *Application) ShortSessionID() string {
	return ShortSessionID(application.SessionID())
}

func ShortSessionID(id string) string { return session.ShortID(strings.TrimSpace(id)) }

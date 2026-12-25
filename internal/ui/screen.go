package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/app"
	modelapi "github.com/levmv/skot/model"
	"github.com/levmv/skot/skills"
)

const (
	transcriptGutter   = 2
	userMarker         = "›"
	resizeInterval     = 75 * time.Millisecond
	transcriptMaxDelay = 200 * time.Millisecond
	themeQueryTimeout  = 150 * time.Millisecond
	terminalBell       = "\a"
	promptHistoryLimit = 50
)

type ConversationAgent interface {
	SessionStatus() agent.SessionStatus
	RunInput(context.Context, agent.Input, agent.EmitFunc) (agent.RunResult, error)
	QueueUserInput(agent.Input) error
	ClaimQueuedInput() (agent.Input, bool)
	PopQueuedInput() (agent.Input, bool)
	QueuedInputs() []string
	State(context.Context) (agent.State, error)
	ToolStatus(string) ([]modelapi.Detail, bool)
	Compact(context.Context) (agent.ContextCompactedRecord, error)
}

type ShellAgent interface {
	RunShell(context.Context, string) (modelapi.ToolResult, error)
	RunPrivateShell(context.Context, string) (modelapi.ToolResult, error)
}

// Agent is the complete screen-to-application boundary. ConversationAgent and
// ShellAgent remain separate because asynchronous helpers use those narrower
// roles directly.
type Agent interface {
	ConversationAgent
	ShellAgent
	PrepareInput(string, ...string) (agent.Input, error)
	Skills() skills.Catalog
	ClearSkills(context.Context) error

	// Configuration.
	CurrentToolSet() string
	ToolSets() []string
	ToolSetTools(string) []string
	SwitchToolSet(context.Context, string) error
	CurrentModel() string
	ModelChoices() []app.ModelChoice
	SwitchModelWithContextWindow(context.Context, string, string, string, int) error
	CurrentReasoningEffort() string
	CurrentScope() string
	ScopeSummary() string
	ScopeNotice() string
	SwitchScope(context.Context, string) error
	FilesystemPaths() (added, protected []FilesystemPath)
	AddDirectory(context.Context, string) error
	RemoveAddedDirectory(context.Context, string) error
	ProtectPath(context.Context, string) error
	UnprotectPath(context.Context, string) error
	CurrentTheme() string
	SwitchTheme(string) error
	CurrentDisplayProfile() string
	SwitchDisplayProfile(string) error

	// Credentials.
	ProviderStatuses() ([]ProviderStatus, error)
	AccountQuotas() app.AccountQuotas
	RefreshAccountQuota(context.Context) error
	Login(context.Context, string, string) error
	BeginBrowserLogin(context.Context, string) (app.BrowserLogin, error)
	Logout(context.Context, string) error

	// Sessions.
	SessionID() string
	Usage(context.Context, uint64) (agent.UsageReport, error)
	StartupNotices() []string
	ListSessions() ([]SessionSummary, error)
	RecentInputs(context.Context, int) ([]string, error)
	ClearSession(context.Context) (string, error)
	ResumeSession(context.Context, string) (string, error)
}

type ProviderStatus = app.ProviderStatus

type ModelChoice = app.ModelChoice

type SessionSummary = app.SessionSummary

type FilesystemPath = app.FilesystemPath

func preferenceAppliedDespiteError(err error) bool {
	return app.IsPreferenceNotPersisted(err)
}

type Config struct {
	ModelURI        string
	ReasoningEffort string
	Root            string
	ToolSet         string
	ScopeSummary    string
}

type pickerKind uint8

const (
	pickerNone pickerKind = iota
	pickerModel
	pickerModelAPI
	pickerToolSet
	pickerScope
	pickerTheme
	pickerDisplay
	pickerLogin
	pickerLogout
	pickerSession
)

// pickerItem is the shared row shape for every picker kind. Zero-valued
// optional fields opt out of kind-specific behavior.
type pickerItem struct {
	value       string
	label       string
	description string
	// activeDetail is shown only while the row is selected: facts that inform
	// the choice already being made rather than the choice between rows. It is
	// appended after the row's own description, so text already on the line
	// keeps its place when the selection lands.
	activeDetail  string
	current       bool
	dimmed        bool
	custom        bool
	dividerBefore bool
	modelURI      string
	efforts       []string
	effortIndex   int
	details       string
	// filesystemPath marks a scope-picker row which names a path instead of a
	// scope. Such a row is never numbered and enter does not choose it; it is
	// managed with the removal key instead.
	filesystemPath filesystemPathRow
	// addRow marks the row which opens the path prompt for its section instead
	// of naming a path of its own.
	addRow bool
}

// managedPath reports a row which names a path the menu manages, as opposed to
// a scope or the row which adds one.
func (item pickerItem) managedPath() bool {
	return item.filesystemPath != notFilesystemPath && !item.addRow
}

// filesystemPathRow is which list a scope-picker path row belongs to.
type filesystemPathRow uint8

const (
	notFilesystemPath filesystemPathRow = iota
	addedDirectoryRow
	protectedPathRow
)

// pickerNavigation is how a picker is driven beyond the arrow keys. Digits
// belong to short lists whose order is fixed; typing belongs to lists long
// enough that reading them is the slow part. Never both.
type pickerNavigation uint8

const (
	navigationArrows pickerNavigation = iota
	navigationSearch
	navigationNumbers
)

type pickerState struct {
	kind  pickerKind
	items []pickerItem
	index int
	query string
	// pendingModel is the selection a protocol picker is completing. It carries
	// the model and effort already chosen, so the answer finishes that switch.
	pendingModel modelSelection
	startupLogin bool
}

// modelSelection is one model switch in progress. api is present only when the
// user chose it; contextWindow preserves an exact value carried by the route.
type modelSelection struct {
	uri           string
	effort        string
	api           string
	contextWindow int
}

func (picker pickerState) active() bool {
	return picker.kind != pickerNone && len(picker.items) != 0
}

type agentEventMsg struct{ event agent.Event }
type transcriptRenderMsg struct{}
type turnTickMsg struct{}

type shellDoneMsg struct {
	result modelapi.ToolResult
	err    error
}

type scopeDoneMsg struct {
	scope   string
	summary string
	notice  string
	err     error
	// change names a filesystem-policy change which is not a scope switch, such
	// as dropping a remembered path. Empty means the scope itself moved.
	change string
}

type compactionDoneMsg struct{ err error }

type agentDoneMsg struct{ err error }

type resumeSessionMsg struct{ idOrPrefix string }
type promptHistoryLoadedMsg struct{ inputs []string }
type themeQueryTimeoutMsg struct{ generation uint64 }

type screenModel struct {
	ctx    context.Context
	agent  Agent
	config Config

	composer    composerState
	skillSearch skillSearchState
	secret      textinput.Model
	picker      pickerState
	transcript  transcriptState
	keymap      keyMap
	keyboard    terminalKeyboardState

	modelChoices   []ModelChoice
	providers      []ProviderStatus
	loginProvider  string
	browserLogin   app.BrowserLogin
	loginSelection modelSelection
	loginReturn    pickerState
	// modelContextSelection is the unknown route whose context window the input
	// line is collecting. An empty URI means ordinary input.
	modelContextSelection modelSelection
	// pathPrompt is the list a typed path will join once the input line is
	// collecting one. notFilesystemPath means ordinary input.
	pathPrompt     filesystemPathRow
	pathCompletion pathCompletionCache
	sessionStatus  agent.SessionStatus
	promptHistory  promptHistoryState

	width  int
	height int
	// frameRowFloor is a transient layout anchor. Blank dynamic rows preserve
	// the screen height released by a folded tool tail until new content fills it.
	frameRowFloor        int
	quitting             bool
	exitErr              error
	pendingSessionAction sessionAction
	focused              bool
	operation            activeOperation
	credentialOperation  activeOperation
	scope                scopeSwitchState
	programOutcome       string
	programStatus        *programStatusReporter

	renderer         *inlineRenderer
	theme            string
	displayProfile   string
	suppressToolHint bool
	themePending     bool
	themeQuery       uint64
	darkTheme        bool
	useStyle         bool

	mutedStyle   lipgloss.Style
	summaryStyle lipgloss.Style
	accentStyle  lipgloss.Style
	errorStyle   lipgloss.Style
	successStyle lipgloss.Style
	warningStyle lipgloss.Style
	userBarStyle lipgloss.Style
	markdown     markdownRenderer
}

func CanUseScreen(in io.Reader, out io.Writer) (*os.File, *os.File, bool) {
	inFile, inOK := in.(*os.File)
	outFile, outOK := out.(*os.File)
	if !inOK || !outOK {
		return nil, nil, false
	}
	return inFile, outFile, canUseTerminalScreen(IsTerminalFile(inFile), IsTerminalFile(outFile))
}

// RunScreen restores the terminal before returning. On context.Canceled, active
// work may still be running; the caller must not wait for it during cleanup.
func RunScreen(ctx context.Context, runtime Agent, config Config, in, out *os.File) (returnErr error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	terminalState, err := term.MakeRaw(in.Fd())
	if err != nil {
		return fmt.Errorf("enter terminal raw mode: %w", err)
	}
	defer func() {
		if err := term.Restore(in.Fd(), terminalState); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("restore terminal: %w", err))
		}
	}()

	model, err := newScreenModel(ctx, runtime, config, out)
	if err != nil {
		return err
	}
	defer func() {
		if err := model.renderer.Stop(); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("stop terminal renderer: %w", err))
		}
	}()

	width, height, err := term.GetSize(out.Fd())
	if err != nil {
		return fmt.Errorf("get terminal size: %w", err)
	}
	model.resize(width, height)
	model.refreshTranscript()
	if !model.themePending {
		if err := model.renderer.RenderFrame(model.inlineFrame(), width, height); err != nil {
			return fmt.Errorf("render terminal: %w", err)
		}
		model.transcript.presented()
	}
	if _, err := io.WriteString(out, ansi.SetModeFocusEvent); err != nil {
		return fmt.Errorf("enable terminal focus reporting: %w", err)
	}
	defer func() {
		if _, err := io.WriteString(out, ansi.ResetModeFocusEvent); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("disable terminal focus reporting: %w", err))
		}
	}()
	// This writer is installed only for the interactive terminal, and all
	// reports run on the same event loop as the inline renderer.
	model.programStatus = &programStatusReporter{out: out}
	if err := model.programStatus.report(model.terminalProgramStatus()); err != nil {
		return fmt.Errorf("report terminal status: %w", err)
	}
	defer func() {
		status := programStatus{state: programResultState(returnErr, "clear")}
		if err := model.programStatus.report(status); err != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("report terminal status: %w", err))
		}
	}()

	program := tea.NewProgram(model, tea.WithInput(in), tea.WithOutput(out), tea.WithContext(ctx), tea.WithoutRenderer())
	resizeCtx, stopResize := context.WithCancel(ctx)
	defer stopResize()
	go watchTerminalSize(resizeCtx, program, out, width, height)

	finalModel, err := program.Run()
	if errors.Is(err, tea.ErrInterrupted) {
		err = context.Canceled
	}
	if final, ok := finalModel.(screenModel); ok {
		err = errors.Join(err, final.exitErr)
	}
	return err
}

func (m *screenModel) quit(err error) tea.Cmd {
	m.quitting = true
	m.exitErr = err
	return tea.Quit
}

func watchTerminalSize(ctx context.Context, program *tea.Program, out *os.File, width, height int) {
	// WithoutRenderer skips Bubble Tea's terminal initialization, so this poller
	// is the only source of size updates after Skot's initial GetSize call.
	ticker := time.NewTicker(resizeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			nextWidth, nextHeight, err := term.GetSize(out.Fd())
			if err != nil || nextWidth <= 0 || nextHeight <= 0 || nextWidth == width && nextHeight == height {
				continue
			}
			width, height = nextWidth, nextHeight
			program.Send(tea.WindowSizeMsg{Width: width, Height: height})
		}
	}
}

func newScreenModel(ctx context.Context, runtime Agent, config Config, out io.Writer) (screenModel, error) {
	composer := newComposerState()
	secret := textinput.New()
	secret.Prompt = ""
	secret.SetWidth(1)
	secret.SetVirtualCursor(false)
	_ = secret.Focus()
	useStyle := shouldUseStyle(out)
	requestedTheme, err := normalizeTheme(runtime.CurrentTheme())
	if err != nil {
		return screenModel{}, err
	}
	// Auto starts dark and is corrected by OSC 11: terminals skew dark, and a
	// dark palette on a light terminal stays readable where the reverse does not.
	darkTheme := requestedTheme != ThemeLight
	displayProfile, err := normalizeDisplayProfile(runtime.CurrentDisplayProfile())
	if err != nil {
		return screenModel{}, err
	}

	m := screenModel{
		ctx:            ctx,
		agent:          runtime,
		config:         config,
		composer:       composer,
		secret:         secret,
		keymap:         newDefaultKeyMap(),
		renderer:       newInlineRenderer(out),
		theme:          requestedTheme,
		displayProfile: displayProfile,
		focused:        true,
		themePending:   requestedTheme == ThemeAuto,
		darkTheme:      darkTheme,
		useStyle:       useStyle,
		modelChoices:   runtime.ModelChoices(),
		transcript:     transcriptState{root: config.Root},
	}
	m.applyTerminalTheme(darkTheme)
	m.syncCommandSuggestions()
	// The banner and the security line are one startup notice rather than two
	// events, so they share a block: separating them would give the scope
	// detail the same weight as the greeting.
	startup := "Skot · type / for commands, ! for shell"
	if security := strings.TrimSpace(config.ScopeSummary); security != "" {
		startup += "\n" + security
	}
	m.addBlock(screenBlockSystem, startup)
	if err := m.loadSessionHistory(); err != nil {
		return screenModel{}, fmt.Errorf("load session history: %w", err)
	}
	m.openStartupLoginPicker()
	return m, nil
}

func (m screenModel) Init() tea.Cmd {
	if m.themePending {
		return tea.Batch(queryTerminalTheme(m.themeQuery), m.refreshAccountQuota())
	}
	return m.refreshAccountQuota()
}

func queryTerminalTheme(generation uint64) tea.Cmd {
	return tea.Batch(
		tea.RequestBackgroundColor,
		tea.Tick(themeQueryTimeout, func(time.Time) tea.Msg {
			return themeQueryTimeoutMsg{generation: generation}
		}),
	)
}

func (m screenModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.quitting {
		return m, nil
	}
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg:
		m.programOutcome = ""
		if m.promptHistory == promptHistoryLoadingAndRecall {
			// A history key can renew the pending recall when it reaches the editor.
			m.promptHistory = promptHistoryLoading
		}
	}
	next, cmd := m.update(msg)
	if err := next.programStatus.report(next.terminalProgramStatus()); err != nil {
		cmd = next.quit(fmt.Errorf("report terminal status: %w", err))
		return next, cmd
	}
	if next.quitting {
		return next, cmd
	}
	if next.themePending {
		return next, cmd
	}
	if event, ok := msg.(agentEventMsg); ok &&
		event.event.Kind == agent.EventTextDelta &&
		!strings.Contains(event.event.Text, "\n") {
		return next, cmd
	}
	// Editor, picker, and queued-input rows can grow without changing the
	// transcript. Account for them before every rendered frame so an active
	// compact tool tail remains inside the mutable terminal viewport.
	next.fitCompactToolTail()
	if err := next.renderer.RenderFrame(next.inlineFrame(), next.width, next.height); err != nil {
		cmd = next.quit(fmt.Errorf("render terminal: %w", err))
		return next, cmd
	}
	next.transcript.presented()
	return next, cmd
}

func (m screenModel) update(msg tea.Msg) (screenModel, tea.Cmd) {
	switch msg := msg.(type) {
	case statusReportMsg:
		if m.pendingSessionAction == sessionActionNone && msg.sessionID == m.agent.SessionID() {
			m.refreshSessionStatus()
			m.addBlock(screenBlockStatus, m.statusReport(msg, time.Now()))
			m.refreshTranscript()
		}
		return m, nil
	case accountQuotaUpdatedMsg:
		return m, tea.Tick(5*time.Second, func(time.Time) tea.Msg { return accountQuotaTickMsg{} })
	case accountQuotaTickMsg:
		return m, m.refreshAccountQuota()
	case promptHistoryLoadedMsg:
		recall := m.promptHistory == promptHistoryLoadingAndRecall
		m.promptHistory = promptHistoryReady
		m.composer.prependHistory(msg.inputs)
		if recall && m.canRecallPromptHistory() && m.composer.historyPrevious() {
			m.syncCommandSuggestions()
		}
		return m, nil
	case browserLoginDoneMsg:
		command := m.finishBrowserLogin(msg)
		m.refreshTranscript()
		return m, command
	case credentialDoneMsg:
		m.finishCredentialUpdate(msg)
		if msg.err != nil {
			m.programOutcome = programResultState(msg.err, "idle")
		}
		m.refreshTranscript()
		return m, nil
	case tea.FocusMsg:
		m.focused = true
		return m, nil
	case tea.BlurMsg:
		m.focused = false
		return m, nil
	case tea.KeyboardEnhancementsMsg:
		m.keyboard.record(msg)
		return m, nil
	case tea.BackgroundColorMsg:
		if !m.themePending {
			return m, nil
		}
		m.themePending = false
		m.applyTerminalTheme(msg.IsDark())
		m.refreshTranscript()
		return m, nil
	case themeQueryTimeoutMsg:
		if !m.themePending || msg.generation != m.themeQuery {
			return m, nil
		}
		// OSC 11 is optional and is sometimes filtered by terminal
		// multiplexers. Auto deliberately falls back to the dark palette.
		m.themePending = false
		return m, nil
	case tea.WindowSizeMsg:
		if msg.Width > 0 && msg.Height > 0 {
			m.resize(msg.Width, msg.Height)
			m.refreshTranscript()
		}
		return m, nil
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	case tea.PasteMsg:
		// Bracketed paste never reaches handleKey, so a searchable picker has
		// to claim it here or a pasted model URI lands in the hidden composer.
		if m.picker.active() && pickerNavigationFor(m.picker.kind) == navigationSearch {
			m.picker.appendQuery(msg.Content)
			return m, nil
		}
		return m.updateInput(msg)
	case agentEventMsg:
		m.applyAgentEvent(msg.event)
		if msg.event.Kind == agent.EventTextDelta {
			if strings.Contains(msg.event.Text, "\n") {
				m.refreshTranscript()
			}
			return m, tea.Batch(waitAgentMsg(m.operation.events), m.scheduleTranscriptRender())
		}
		m.operation.renderPending = false
		m.refreshTranscript()
		return m, waitAgentMsg(m.operation.events)
	case transcriptRenderMsg:
		if !m.operation.renderPending {
			return m, nil
		}
		m.operation.renderPending = false
		m.refreshTranscript()
		return m, nil
	case turnTickMsg:
		if m.pendingSessionAction != sessionActionNone {
			return m, scheduleTurnTick()
		}
		m.refreshSessionStatus()
		if m.refreshProcessResults() {
			m.refreshTranscript()
		}
		if !m.operation.isTurn() && !m.maintenanceOperation().isMaintenance() && !m.hasRunningProcesses() {
			return m, nil
		}
		return m, scheduleTurnTick()
	case shellDoneMsg:
		m.refreshSessionStatus()
		m.finishShell(msg.result, msg.err, time.Now())
		m.programOutcome = shellProgramResultState(msg.result, msg.err)
		m.refreshTranscript()
		return m, nil
	case scopeDoneMsg:
		m.finishScopeSwitch(msg)
		if msg.err != nil {
			m.programOutcome = programResultState(msg.err, "idle")
		}
		cmd := m.continueSessionAction()
		m.refreshTranscript()
		return m, cmd
	case compactionDoneMsg:
		cmd := m.finishCompaction(msg)
		m.programOutcome = programResultState(msg.err, "done")
		m.refreshTranscript()
		return m, cmd
	case sessionClearedMsg:
		m.finishClearSession(msg)
		m.programOutcome = programResultState(msg.err, "idle")
		m.refreshTranscript()
		return m, nil
	case resumeSessionMsg:
		m.programOutcome = ""
		m.resumeSession(msg.idOrPrefix)
		m.refreshTranscript()
		return m, nil
	case agentDoneMsg:
		m.programOutcome = programResultState(msg.err, "done")
		m.transcript.settleAssistant()
		if msg.err == nil {
			m.finishModelRetryNotice()
		} else {
			m.removeModelRetryNotice()
		}
		m.finishTurnChanges()
		if msg.err != nil {
			m.reportFailedTurn(msg.err)
		}
		m.finishTurnDuration(time.Now())
		m.operation.clear()
		if m.pendingSessionAction != sessionActionNone {
			cmd := m.continueSessionAction()
			m.refreshTranscript()
			return m, cmd
		}
		m.refreshSessionStatus()
		if input, ok := m.agent.ClaimQueuedInput(); ok {
			m.addUserBlock(input.Text, input.InstructionReferences())
			cmd := m.startTurn(input)
			m.refreshTranscript()
			return m, cmd
		}
		m.refreshTranscript()
		if !m.focused {
			return m, tea.Raw(terminalBell)
		}
		return m, nil
	default:
		return m.updateInput(msg)
	}
}

func (m screenModel) View() tea.View { return tea.NewView("") }

func (m *screenModel) resize(width, height int) {
	if m.width != width || m.height != height {
		m.frameRowFloor = 0
	}
	m.width = width
	m.height = height
	m.composer.resize(m.contentWidth(), height)
	m.secret.SetWidth(m.contentWidth())
}

func (m screenModel) inlineFrame() inlineFrame {
	dynamic, editorDynamicStart := m.baseInlineDynamic()
	padding := max(0, m.frameRowFloor-len(m.transcript.lines)-len(dynamic))
	if padding > 0 {
		dynamic = append(make([]string, padding), dynamic...)
		if editorDynamicStart >= 0 {
			editorDynamicStart += padding
		}
	}

	var cursor *tea.Cursor
	if editorDynamicStart >= 0 {
		if editorCursor := m.editorCursor(); editorCursor != nil {
			copy := *editorCursor
			copy.Position.X += m.transcriptGutterWidth()
			copy.Position.Y += len(m.transcript.lines) + editorDynamicStart
			cursor = &copy
		}
	}
	return inlineFrame{
		transcript:          m.transcript.lines,
		dynamic:             dynamic,
		cursor:              cursor,
		transcriptChanged:   m.transcript.dirty,
		transcriptDirtyFrom: m.transcript.dirtyFrom,
	}
}

func (m screenModel) baseInlineFrameRows() int {
	dynamic, _ := m.baseInlineDynamic()
	return len(m.transcript.lines) + len(dynamic)
}

func (m screenModel) baseInlineDynamic() ([]string, int) {
	if m.pendingSessionAction != sessionActionNone {
		// Cancellation and session replacement can hold application locks. Keep
		// rendering independent of its getters so Ctrl+C remains responsive.
		line := "Clearing session"
		if m.pendingSessionAction == sessionActionExit {
			line = "Exiting"
		}
		line += " (ctrl+c to force exit)"
		return []string{"", m.marked(" ", m.mutedStyle.Render(line))}, -1
	}
	// The idle working line doubles as the gap above the composer, so it is
	// dropped when the transcript already ends in one: the same blank-run
	// collapsing the transcript does, applied across the seam to the dynamic area.
	var dynamic []string
	if working := m.workingLine(); working != "" {
		dynamic = append(dynamic, working, "")
	} else if !transcriptEndsBlank(m.transcript.lines) {
		dynamic = append(dynamic, "")
	}
	editorDynamicStart := -1
	if maintenance := m.maintenanceOperation(); maintenance.isMaintenance() {
		elapsed := formatTurnDuration(time.Since(maintenance.startedAt))
		dynamic = append(dynamic, m.marked(" ", m.mutedStyle.Render(maintenance.label()+" ("+elapsed+" · esc to interrupt)")))
		if maintenance.kind == operationCompaction {
			if queued := m.queuedLine(); queued != "" {
				dynamic = append(dynamic, queued)
			}
			editorDynamicStart = len(dynamic)
			dynamic = append(dynamic, m.markedEditorLines()...)
		}
	} else if m.picker.active() {
		dynamic = append(dynamic, m.renderPicker()...)
	} else {
		if queued := m.queuedLine(); queued != "" {
			dynamic = append(dynamic, queued)
		}
		if prompt := m.pathPromptLine(); prompt != "" {
			dynamic = append(dynamic, prompt)
		}
		if prompt := m.modelContextPromptLine(); prompt != "" {
			dynamic = append(dynamic, prompt)
		}
		editorDynamicStart = len(dynamic)
		dynamic = append(dynamic, m.markedEditorLines()...)
		dynamic = append(dynamic, m.renderCommandSuggestions()...)
	}
	dynamic = append(dynamic, "", m.marked(" ", m.footerLine()))

	return dynamic, editorDynamicStart
}

func (m screenModel) markedEditorLines() []string {
	lines := strings.Split(strings.TrimSuffix(m.editorView(), "\n"), "\n")
	for index, line := range lines {
		marker := " "
		if index == 0 {
			marker = userMarker
		}
		lines[index] = m.marked(marker, line)
	}
	return lines
}

func (m screenModel) editorView() string {
	if m.loginProvider != "" {
		return m.secret.View()
	}
	return m.composer.view()
}

func (m screenModel) editorCursor() *tea.Cursor {
	if m.loginProvider != "" {
		return m.secret.Cursor()
	}
	return m.composer.cursor()
}

func (m screenModel) workingLine() string {
	if !m.operation.isTurn() {
		return ""
	}
	elapsed := formatTurnDuration(time.Since(m.operation.startedAt))
	return m.marked(" ", m.mutedStyle.Render("Working ("+elapsed+" · esc to interrupt)"))
}

func (m screenModel) queuedLine() string {
	queued := m.agent.QueuedInputs()
	if len(queued) == 0 {
		return ""
	}
	text := "pending steer: " + compactSingleLine(queued[len(queued)-1], 120)
	if len(queued) > 1 {
		text = fmt.Sprintf("pending steers %d · latest: %s", len(queued), compactSingleLine(queued[len(queued)-1], 120))
	}
	return m.marked(" ", m.mutedStyle.Render(text))
}

func (m screenModel) contentWidth() int {
	width := m.width
	if width <= 0 {
		width = 20
	}
	return max(1, width-m.transcriptGutterWidth()-1)
}

func (m screenModel) transcriptGutterWidth() int {
	if m.width <= 0 {
		return transcriptGutter
	}
	return min(transcriptGutter, max(0, m.width-2))
}

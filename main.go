package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/app"
	productlimits "github.com/levmv/skot/internal/limits"
	"github.com/levmv/skot/internal/session"
	"github.com/levmv/skot/internal/state"
	"github.com/levmv/skot/internal/ui"
	"github.com/levmv/skot/model"
	"github.com/levmv/skot/model/transport"
	workspacetools "github.com/levmv/skot/tools"
)

type cliConfig struct {
	modelURI             string
	reasoningEffort      string
	modelAPI             string
	baseURL              string
	contextWindow        int
	retryBudget          string
	streamIdleTimeout    string
	maxToolIterations    string
	systemPrompt         string
	systemPromptExplicit bool
	systemPromptFile     string
	toolsFile            string
	home                 string
	journalPath          string
	root                 string
	toolSet              string
	saveSession          bool
	scope                string
	addedPaths           stringListFlag
	protectedPaths       stringListFlag
	skillReferences      stringListFlag
	verbose              bool
	jsonOutput           bool
	showVersion          bool
}

type cliInvocation struct {
	resume        bool
	update        bool
	sessionPrefix string
	args          []string
}

type stringListFlag []string

func (values *stringListFlag) String() string { return strings.Join(*values, ",") }

func (values *stringListFlag) Set(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return errors.New("value cannot be empty")
	}
	*values = append(*values, value)
	return nil
}

func main() {
	if workspacetools.RunBoundaryChildIfRequested() {
		return
	}
	if workspacetools.RunJobWorkerIfRequested() {
		return
	}
	workspacetools.HardenSupervisor()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	err := transport.SetZstdConcurrency(1)
	if err == nil {
		err = run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	// Restore default signal handling before best-effort stderr reporting and
	// bound the write so a merged 2>&1 blocked pipe cannot hang process exit.
	cancel()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		_ = writeContext(ctx, os.Stderr, []byte(fmt.Sprintf("sk: %s\n", ui.TerminalText(os.Stderr, err.Error()))))
		os.Exit(exitCodeFor(err))
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (returnErr error) {
	defaultHome := strings.TrimSpace(os.Getenv("SK_HOME"))
	systemPromptEnv, systemPromptEnvSet := os.LookupEnv("SK_SYSTEM_PROMPT")
	if resolved, err := state.ResolveHome(defaultHome); err == nil {
		// Resolution is best-effort until flags are parsed so `sk -version` does
		// not depend on a usable home directory. app.Open validates it for every
		// invocation that actually needs local data.
		defaultHome = resolved
	}
	flags := flag.NewFlagSet("sk", flag.ContinueOnError)
	flags.SetOutput(stderr)
	config := cliConfig{}
	flags.StringVar(&config.modelURI, "model", envOr("SK_MODEL", app.DefaultModelURI), "model in provider/model form")
	flags.StringVar(&config.reasoningEffort, "reasoning-effort", strings.TrimSpace(os.Getenv("SK_REASONING_EFFORT")), "model reasoning effort; the accepted values depend on the route, for example default, off, high, or max")
	flags.StringVar(&config.modelAPI, "model-api", strings.TrimSpace(os.Getenv("SK_MODEL_API")), "override model API for every selected model (implemented: chat_completions, responses, anthropic_messages, gemini)")
	flags.StringVar(&config.baseURL, "base-url", strings.TrimSpace(os.Getenv("SK_BASE_URL")), "override provider API base URL")
	flags.IntVar(&config.contextWindow, "context-window", 0, "override model context window in tokens (0 uses model metadata)")
	flags.StringVar(&config.retryBudget, "retry-budget", strings.TrimSpace(os.Getenv("SK_RETRY_BUDGET")), fmt.Sprintf("wall-clock budget for one logical model request, attempts included (default %s)", app.DefaultRetryBudget))
	flags.StringVar(&config.streamIdleTimeout, "stream-idle-timeout", strings.TrimSpace(os.Getenv("SK_STREAM_IDLE_TIMEOUT")), fmt.Sprintf("maximum silence between model stream payloads (default %s)", app.DefaultStreamIdleTimeout))
	flags.StringVar(&config.maxToolIterations, "max-tool-iterations", strings.TrimSpace(os.Getenv("SK_MAX_TOOL_ITERATIONS")), fmt.Sprintf("maximum completed model-to-tool cycles per run, or unlimited (default unlimited interactively, %d otherwise)", agent.DefaultMaxToolIterations))
	flags.StringVar(&config.systemPrompt, "system-prompt", systemPromptEnv, "system instructions; empty disables system and project instructions")
	flags.StringVar(&config.systemPromptFile, "system-prompt-file", strings.TrimSpace(os.Getenv("SK_SYSTEM_PROMPT_FILE")), "system instructions from a file")
	flags.StringVar(&config.toolsFile, "tools-file", strings.TrimSpace(os.Getenv("SK_TOOLS_FILE")), "external program tool definitions (default: tools.json in the Skot data directory)")
	flags.StringVar(&config.home, "home", defaultHome, "Skot data directory")
	flags.StringVar(&config.journalPath, "journal", "", "JSONL session journal to keep and resume")
	flags.StringVar(&config.root, "root", envOr("SK_ROOT", "."), "workspace root")
	flags.StringVar(&config.toolSet, "tools", envOr("SK_TOOLS", app.ToolSetDefault), "tool set available to the model")
	flags.BoolVar(&config.saveSession, "save-session", false, "keep a resumable session for a one-shot invocation")
	flags.StringVar(&config.scope, "scope", envOr("SK_SCOPE", string(app.ScopeWorkspace)), "model filesystem scope: workspace or machine")
	flags.Var(&config.addedPaths, "add-dir", "add a directory tree to workspace scope (repeatable)")
	flags.Var(&config.protectedPaths, "protect-path", "deny model access to a path (repeatable)")
	flags.Var(&config.skillReferences, "skill", "installed skill for a one-shot request: name or absolute SKILL.md path (repeatable)")
	flags.BoolVar(&config.verbose, "v", false, "show model attempts and status")
	flags.BoolVar(&config.jsonOutput, "json", false, "emit one versioned JSON result on stdout")
	flags.BoolVar(&config.showVersion, "version", false, "print the Skot version and exit")
	flags.Usage = func() { writeCLIUsage(flags) }
	if err := flags.Parse(args); err != nil {
		return model.MarkInvalidRequest(err)
	}
	setFlags := make(map[string]bool)
	flags.Visit(func(value *flag.Flag) { setFlags[value.Name] = true })
	config.systemPromptExplicit = setFlags["system-prompt"] || systemPromptEnvSet
	parsedOffset := len(args) - flags.NArg()
	explicitPrompt := parsedOffset > 0 && args[parsedOffset-1] == "--"
	if config.showVersion {
		return writeContext(ctx, stdout, []byte(fmt.Sprintf("sk %s\n", version)))
	}
	invocation := parseInvocation(flags.Args(), explicitPrompt)
	if invocation.update {
		if len(invocation.args) != 0 {
			return model.MarkInvalidRequest(errors.New("update does not accept arguments; put -- before the text to send it as a prompt"))
		}
		return runUpdateCommand(ctx, stdout, config.home)
	}
	if invocation.resume && !session.LooksLikeIDPrefix(invocation.sessionPrefix) {
		return model.MarkInvalidRequest(fmt.Errorf("%q is not a session ID; put -- before the text to send it as a prompt", invocation.sessionPrefix))
	}
	retryBudget, err := parsePositiveDuration(config.retryBudget, "retry budget")
	if err != nil {
		return model.MarkInvalidRequest(err)
	}
	streamIdleTimeout, err := parsePositiveDuration(config.streamIdleTimeout, "stream idle timeout")
	if err != nil {
		return model.MarkInvalidRequest(err)
	}
	maxToolIterations, err := parsePositiveIntOrUnlimited(config.maxToolIterations, "max tool iterations")
	if err != nil {
		return model.MarkInvalidRequest(err)
	}
	if strings.TrimSpace(config.systemPromptFile) != "" {
		if config.systemPromptExplicit {
			return model.MarkInvalidRequest(errors.New("set system instructions with -system-prompt or -system-prompt-file, not both"))
		}
		config.systemPrompt, err = loadPromptFile(config.systemPromptFile, "system prompt")
		if err != nil {
			return model.MarkInvalidRequest(err)
		}
		config.systemPromptExplicit = true
	}
	modelExplicit := setFlags["model"] || strings.TrimSpace(os.Getenv("SK_MODEL")) != ""
	reasoningEffortExplicit := setFlags["reasoning-effort"] || strings.TrimSpace(os.Getenv("SK_REASONING_EFFORT")) != ""
	toolSetExplicit := setFlags["tools"] || strings.TrimSpace(os.Getenv("SK_TOOLS")) != ""
	scopeExplicit := setFlags["scope"] || strings.TrimSpace(os.Getenv("SK_SCOPE")) != ""
	inFile, outFile, terminalScreen := ui.CanUseScreen(stdin, stdout)
	interactive := len(invocation.args) == 0 && terminalScreen
	if interactive && len(config.skillReferences) != 0 {
		return model.MarkInvalidRequest(errors.New("-skill requires a prompt or piped input"))
	}
	var prompt string
	if !interactive {
		prompt, err = readPrompt(ctx, invocation.args, stdin)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			return model.MarkInvalidRequest(err)
		}
	}

	application, err := app.Open(ctx, app.Config{
		Version: version,
		Home:    config.home, Root: config.root,
		ModelURI: config.modelURI, ReasoningEffort: config.reasoningEffort, ModelAPI: config.modelAPI,
		ModelExplicit: modelExplicit, ReasoningEffortExplicit: reasoningEffortExplicit,
		BaseURL: config.baseURL, ContextWindow: config.contextWindow,
		RetryBudget: retryBudget, StreamIdleTimeout: streamIdleTimeout, MaxToolIterations: maxToolIterations,
		SystemPrompt: config.systemPrompt, SystemPromptExplicit: config.systemPromptExplicit,
		ToolsFile: config.toolsFile,
		ToolSet:   config.toolSet, ToolSetExplicit: toolSetExplicit,
		Scope: config.scope, ScopeExplicit: scopeExplicit,
		AddedPaths: append([]string(nil), config.addedPaths...), ProtectedPaths: append([]string(nil), config.protectedPaths...),
		JournalPath: config.journalPath, Resume: invocation.resume, ResumePrefix: invocation.sessionPrefix,
		SaveSession: config.saveSession, Interactive: interactive,
	})
	if err != nil {
		return err
	}
	defer func() {
		if interactive {
			if errors.Is(returnErr, context.Canceled) {
				return
			}
			returnErr = errors.Join(returnErr, waitForCleanup(ctx, func() error {
				// Close drops the session, so print its resume hint first.
				writeDetachedJobs(ctx, stderr, application.RunningDetachedJobs())
				if application.HasUserTurn() {
					writeResumeHint(ctx, stderr, application.ShortSessionID())
				}
				return application.Close()
			}))
		} else {
			returnErr = errors.Join(returnErr, application.Close())
		}
	}()
	for _, notice := range application.StartupNotices() {
		_ = writeContext(ctx, stderr, []byte("sk: "+ui.TerminalText(stderr, notice)+"\n"))
	}
	if interactive {
		return ui.RunScreen(ctx, application, ui.Config{
			ModelURI:        application.CurrentModel(),
			ReasoningEffort: application.CurrentReasoningEffort(),
			Root:            application.Root(),
			ToolSet:         application.CurrentToolSet(),
			ScopeSummary:    application.ScopeSummary(),
		}, inFile, outFile)
	}
	return runOneShot(ctx, application, config, prompt, stdout, stderr)
}

func runOneShot(ctx context.Context, application *app.Application, config cliConfig, prompt string, stdout, stderr io.Writer) error {
	measureUsage := config.verbose || config.jsonOutput
	var usageBefore uint64
	if measureUsage {
		state, err := application.State(ctx)
		if err != nil {
			return fmt.Errorf("read usage before run: %w", err)
		}
		usageBefore = state.LastSequence
	}
	var observer *runEventObserver
	var emit agent.EmitFunc
	var progress *ui.AnswerProgress
	if measureUsage {
		observer = &runEventObserver{verbose: verboseEmitter(ctx, config.verbose, stderr)}
		emit = observer.emit
	} else if progress = ui.NewAnswerProgress(stdout, application.Root()); progress != nil {
		// Verbose and JSON runs write their own output while the run works.
		emit = progress.Emit
		defer progress.Finish("")
	}
	startedAt := time.Now()
	sessionWasResumable := application.SessionID() != ""
	input, runErr := application.PrepareInput(prompt, config.skillReferences...)
	var result agent.RunResult
	if runErr == nil {
		result, runErr = application.RunInput(ctx, input, emit)
	} else {
		runErr = model.MarkInvalidRequest(runErr)
	}
	durationMillis := time.Since(startedAt).Milliseconds()
	var usage model.TokenCounts
	var accounting *agent.UsageReport
	if measureUsage {
		report, err := application.Usage(context.WithoutCancel(ctx), usageBefore)
		if err != nil {
			return errors.Join(runErr, fmt.Errorf("read usage after run: %w", err))
		}
		usage = report.Usage
		accounting = &report
	}
	if config.jsonOutput && (runErr == nil || result.RunID != "" || result.Answer != "" || len(accounting.Attempts) != 0) {
		reasoningEffort := application.CurrentReasoningEffort()
		if reasoningEffort == "" {
			reasoningEffort = "default"
		}
		metadata := jsonRunMetadata{
			DurationMillis:   durationMillis,
			Model:            application.CurrentModel(),
			ReasoningEffort:  reasoningEffort,
			ToolSet:          application.CurrentToolSet(),
			SystemPromptMode: systemPromptMode(config.systemPrompt, config.systemPromptExplicit),
			ModelAttempts:    int(observer.modelAttempts.Load()),
			Accounting:       accounting,
		}
		if err := writeJSONResult(ctx, stdout, result, usage, application.SessionID(), metadata, runErr); err != nil {
			return errors.Join(runErr, fmt.Errorf("write JSON result: %w", err))
		}
	} else if progress != nil {
		if err := progress.Finish(result.Answer); err != nil {
			return errors.Join(runErr, fmt.Errorf("write answer: %w", err))
		}
	} else if runErr == nil || result.Answer != "" {
		if err := writeContext(ctx, stdout, []byte(ui.AnswerText(stdout, result.Answer)+"\n")); err != nil {
			return errors.Join(runErr, fmt.Errorf("write answer: %w", err))
		}
	}
	if config.verbose && !config.jsonOutput && accounting != nil {
		_ = writeContext(ctx, stderr, []byte(fmt.Sprintf("[usage: prompt=%d cached=%d cache_write=%d completion=%d reasoning=%d total=%d complete=%t]\n",
			usage.InputTokens, usage.CachedInputTokens, usage.CacheWriteInputTokens, usage.OutputTokens, usage.ReasoningTokens, usage.TotalTokens, accounting.Complete)))
	}
	autoRetained := !sessionWasResumable && application.SessionID() != ""
	writeDetachedJobs(ctx, stderr, application.RunningDetachedJobs())
	if config.saveSession || len(result.DetachedJobs) != 0 || autoRetained {
		writeResumeHint(ctx, stderr, application.ShortSessionID())
	}
	return runErr
}

func systemPromptMode(prompt string, explicit bool) string {
	if !explicit {
		return "default"
	}
	if strings.TrimSpace(prompt) == "" {
		return "none"
	}
	return "custom"
}

// writeDetachedJobs names work that keeps running after Skot exits, so it is
// not forgotten once the conversation is gone.
func writeDetachedJobs(ctx context.Context, output io.Writer, jobs []workspacetools.DetachedJob) {
	if len(jobs) == 0 {
		return
	}
	var text strings.Builder
	text.WriteString("Still running in the background:\n")
	for _, job := range jobs {
		limit := "no time limit"
		if job.Timeout > 0 {
			limit = job.Remaining.Round(time.Second).String() + " left"
		}
		fmt.Fprintf(&text, "  %s  %s  (%s)\n", job.ID, ui.TerminalText(output, job.Command), limit)
	}
	_ = writeContext(ctx, output, []byte(text.String()))
}

// writeResumeHint prints nothing for sessions Skot cannot address, such as an
// external journal opened with -journal.
func writeResumeHint(ctx context.Context, output io.Writer, id string) {
	if id == "" {
		return
	}
	_ = writeContext(ctx, output, []byte(fmt.Sprintf("Resume with: sk resume %s\n", id)))
}

func parseInvocation(args []string, explicitPrompt bool) cliInvocation {
	if explicitPrompt || len(args) == 0 {
		return cliInvocation{args: args}
	}
	if strings.EqualFold(args[0], "update") {
		return cliInvocation{update: true, args: args[1:]}
	}
	if !strings.EqualFold(args[0], "resume") {
		return cliInvocation{args: args}
	}
	invocation := cliInvocation{resume: true}
	if len(args) > 1 {
		invocation.sessionPrefix = strings.TrimSpace(args[1])
		invocation.args = args[2:]
	}
	return invocation
}

func writeCLIUsage(flags *flag.FlagSet) {
	output := flags.Output()
	fmt.Fprintln(output, "Skot is a terminal agent for working with local files and tools.")
	fmt.Fprintln(output)
	fmt.Fprintln(output, "Usage:")
	fmt.Fprintln(output, "  sk [flags] [prompt...]")
	fmt.Fprintln(output, "  sk [flags] resume")
	fmt.Fprintln(output, "  sk [flags] resume <id-or-prefix> [prompt...]")
	fmt.Fprintln(output, "  sk [flags] update")
	fmt.Fprintln(output, "  sk [flags] -- [prompt...]")
	fmt.Fprintln(output)
	fmt.Fprintln(output, "With no prompt, Skot opens a new persistent interactive session.")
	fmt.Fprintln(output, "Bare resume continues the latest session in the current workspace.")
	fmt.Fprintln(output, "Update replaces a release build with the latest Skot release.")
	fmt.Fprintln(output)
	fmt.Fprintln(output, "Flags:")
	flags.PrintDefaults()
}

func readPrompt(ctx context.Context, args []string, stdin io.Reader) (string, error) {
	if len(args) != 0 {
		prompt := strings.TrimSpace(strings.Join(args, " "))
		if prompt == "" {
			return "", errors.New("prompt is empty")
		}
		return prompt, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if file, ok := stdin.(*os.File); ok {
		info, err := file.Stat()
		if err != nil {
			return "", fmt.Errorf("inspect stdin: %w", err)
		}
		if info.Mode()&os.ModeCharDevice != 0 {
			return "", errors.New("prompt is required when the interactive screen is unavailable")
		}
	}
	type readResult struct {
		data []byte
		err  error
	}
	done := make(chan readResult, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(stdin, productlimits.MaxPipedInputBytes+1))
		done <- readResult{data: data, err: err}
	}()
	var result readResult
	select {
	case result = <-done:
	case <-ctx.Done():
		if deadliner, ok := stdin.(interface{ SetReadDeadline(time.Time) error }); ok {
			_ = deadliner.SetReadDeadline(time.Now())
		}
		return "", ctx.Err()
	}
	if result.err != nil {
		return "", fmt.Errorf("read stdin: %w", result.err)
	}
	if len(result.data) > productlimits.MaxPipedInputBytes {
		return "", fmt.Errorf("stdin exceeds %d bytes", productlimits.MaxPipedInputBytes)
	}
	prompt := strings.TrimSpace(string(result.data))
	if prompt == "" {
		return "", errors.New("stdin is empty")
	}
	return prompt, nil
}

// finalWriteGrace bounds post-cancellation writes (such as a cancelled JSON
// summary or final stderr diagnostics) so a live consumer still receives them
// while a full, unread pipe cannot hang exit.
const finalWriteGrace = 250 * time.Millisecond

func writeContext(ctx context.Context, output io.Writer, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	writeCtx := ctx
	cancel := func() {}
	if ctx.Err() != nil {
		writeCtx, cancel = context.WithTimeout(context.Background(), finalWriteGrace)
	}
	defer cancel()
	done := make(chan error, 1)
	go func() {
		remaining := data
		for len(remaining) > 0 {
			written, err := output.Write(remaining)
			if err != nil {
				done <- err
				return
			}
			if written <= 0 {
				done <- io.ErrShortWrite
				return
			}
			remaining = remaining[written:]
		}
		done <- nil
	}()
	select {
	case err := <-done:
		return err
	case <-writeCtx.Done():
		if deadliner, ok := output.(interface{ SetWriteDeadline(time.Time) error }); ok {
			_ = deadliner.SetWriteDeadline(time.Now())
		}
		return writeCtx.Err()
	}
}

func loadPromptFile(path, setting string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", setting, err)
	}
	prompt := strings.TrimSpace(string(data))
	if prompt == "" {
		return "", fmt.Errorf("%s file %s is empty", setting, path)
	}
	return prompt, nil
}

func verboseEmitter(ctx context.Context, enabled bool, output io.Writer) agent.EmitFunc {
	if !enabled {
		return nil
	}
	var stopped atomic.Bool
	return func(event agent.Event) {
		if stopped.Load() {
			return
		}
		var text string
		switch event.Kind {
		case agent.EventModelAttemptStarted:
			text = fmt.Sprintf("sk: model attempt %s\n", event.AttemptID)
		case agent.EventModelAttemptDiscarded:
			text = fmt.Sprintf("sk: discarded attempt: %s\n", event.Text)
		case agent.EventModelRetryScheduled:
			text = fmt.Sprintf("sk: %s\n", event.Text)
		case agent.EventToolStarted:
			text = fmt.Sprintf("sk: tool %s\n", event.Call.Name)
		case agent.EventToolFinished:
			if event.Result.Error {
				text = fmt.Sprintf("sk: tool %s failed: %s\n", event.Call.Name, event.Result.Content.Text())
			}
		case agent.EventToolRejected:
			text = fmt.Sprintf("sk: tool %s rejected: %s\n", event.Call.Name, event.Result.Content.Text())
		case agent.EventStatus, agent.EventBoundaryDelivered, agent.EventContextCompacted, agent.EventToolResultsPruned:
			text = fmt.Sprintf("sk: %s\n", event.Text)
		case agent.EventRunFinished:
			if event.ToolLimitReached {
				text = fmt.Sprintf("sk: %s (tool iteration limit reached)\n", event.Status)
			} else {
				text = fmt.Sprintf("sk: %s\n", event.Status)
			}
		}
		if text != "" {
			if err := writeContext(ctx, output, []byte(ui.TerminalText(output, text))); err != nil {
				stopped.Store(true)
			}
		}
	}
}

type runEventObserver struct {
	modelAttempts atomic.Int64
	verbose       agent.EmitFunc
}

func (observer *runEventObserver) emit(event agent.Event) {
	if event.Kind == agent.EventModelAttemptStarted {
		observer.modelAttempts.Add(1)
	}
	if observer.verbose != nil {
		observer.verbose(event)
	}
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func parsePositiveDuration(value, name string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", name, value, err)
	}
	if duration <= 0 {
		return 0, fmt.Errorf("%s must be positive", name)
	}
	return duration, nil
}

func parsePositiveIntOrUnlimited(value, name string) (int, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	if strings.EqualFold(value, "unlimited") {
		return -1, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("invalid %s %q: use a positive integer or unlimited", name, value)
	}
	return parsed, nil
}

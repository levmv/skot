package tools

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/levmv/skot/agent"
	"github.com/levmv/skot/model"
)

const (
	defaultProgramTimeout = 10 * time.Minute
	maxProgramTimeout     = time.Hour
	programBackgroundArg  = "background"
)

var programToolNamePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)

// BackgroundMode decides whether a configured program tool may leave work
// running after its call returns. Never is the zero-value default. Auto adds a
// boolean background argument to the model-visible schema; always starts every
// call as a managed job.
type BackgroundMode string

const (
	BackgroundNever  BackgroundMode = "never"
	BackgroundAuto   BackgroundMode = "auto"
	BackgroundAlways BackgroundMode = "always"
)

// ProgramTool declares one executable-backed model tool. The JSON tags are a
// user-facing file format; arguments are passed to Command on stdin as one JSON
// object. Stdout is model-facing output; non-empty stderr is captured separately
// and appended to that output under a `stderr:` header.
type ProgramTool struct {
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Command      []string          `json:"command"`
	Parameters   jsontext.Value    `json:"parameters"`
	Timeout      int               `json:"timeout,omitzero"`
	Workdir      string            `json:"workdir,omitempty"`
	ParallelSafe bool              `json:"parallel_safe,omitzero"`
	Background   BackgroundMode    `json:"background,omitempty"`
	Yield        int               `json:"yield,omitzero"`
	Detach       bool              `json:"detach,omitzero"`
	Env          map[string]string `json:"env,omitempty"`

	// inputSchema is populated by normalize and includes any synthetic arguments
	// which are model-visible but absent from the user's declaration.
	inputSchema jsontext.Value
}

// ProgramToolConfig is the top-level tools.json document.
type ProgramToolConfig struct {
	Tools []ProgramTool `json:"tools"`
}

// ResolvedProgramTool keeps a runnable tool and the secret-free description of
// how it will execute together, so callers cannot accidentally let the model
// catalog and the journal snapshot drift apart.
type ResolvedProgramTool struct {
	Tool     agent.Tool
	Snapshot agent.ProgramToolSnapshot
	// CanBackground means any tool set containing Tool must also contain job.
	CanBackground bool
}

// ProgramToolDescriptor exposes the model-visible part of a declaration
// without resolving its executable. It lets callers validate exact tool sets
// before binding only the declarations selected for a runtime.
type ProgramToolDescriptor struct {
	Tool agent.Tool
	// CanBackground means any tool set containing Tool must also contain job.
	CanBackground bool
}

// LoadProgramTools reads and validates a tools.json file. A missing file is an
// empty catalog; an existing malformed file is a configuration error.
func LoadProgramTools(path string) (ProgramToolConfig, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ProgramToolConfig{}, nil
	}
	if err != nil {
		return ProgramToolConfig{}, fmt.Errorf("read tool config %s: %w", path, err)
	}
	var config ProgramToolConfig
	if err := json.Unmarshal(raw, &config, json.RejectUnknownMembers(true)); err != nil {
		return ProgramToolConfig{}, fmt.Errorf("parse tool config %s: %w", path, err)
	}
	seen := make(map[string]struct{}, len(config.Tools))
	for index := range config.Tools {
		tool := &config.Tools[index]
		label := strings.TrimSpace(tool.Name)
		if label == "" {
			label = fmt.Sprintf("entry %d", index+1)
		}
		if err := tool.normalize(); err != nil {
			return ProgramToolConfig{}, fmt.Errorf("tool %s in %s: %w", label, path, err)
		}
		if _, exists := seen[tool.Name]; exists {
			return ProgramToolConfig{}, fmt.Errorf("tool config %s declares %q twice", path, tool.Name)
		}
		seen[tool.Name] = struct{}{}
	}
	return config, nil
}

func (tool *ProgramTool) normalize() error {
	tool.Name = strings.TrimSpace(tool.Name)
	if !programToolNamePattern.MatchString(tool.Name) {
		return errors.New("name must start with a letter and contain only letters, digits, and underscores")
	}
	tool.Description = strings.TrimSpace(tool.Description)
	if tool.Description == "" {
		return errors.New("description is required")
	}
	if len(tool.Command) == 0 || strings.TrimSpace(tool.Command[0]) == "" {
		return errors.New("command must name a program to run")
	}
	tool.Command = slices.Clone(tool.Command)
	tool.Command[0] = strings.TrimSpace(tool.Command[0])
	if strings.IndexByte(tool.Command[0], 0) >= 0 {
		return errors.New("command program contains a NUL byte")
	}
	for index, argument := range tool.Command[1:] {
		if strings.IndexByte(argument, 0) >= 0 {
			return fmt.Errorf("command argument %d contains a NUL byte", index+2)
		}
	}
	if tool.Background == "" {
		tool.Background = BackgroundNever
	}
	parameters, inputSchema, err := normalizeProgramSchemas(tool.Parameters, tool.Background == BackgroundAuto)
	if err != nil {
		return err
	}
	tool.Parameters = parameters
	tool.inputSchema = inputSchema
	if tool.Timeout < 0 {
		return errors.New("timeout cannot be negative")
	}
	if tool.Timeout > int(maxProgramTimeout/time.Second) {
		return fmt.Errorf("timeout cannot exceed %d seconds", int(maxProgramTimeout/time.Second))
	}
	tool.Workdir = strings.TrimSpace(tool.Workdir)
	if filepath.IsAbs(tool.Workdir) {
		return fmt.Errorf("workdir %q must be relative to the workspace root", tool.Workdir)
	}
	switch tool.Background {
	case BackgroundNever, BackgroundAuto, BackgroundAlways:
	default:
		return fmt.Errorf("background %q must be one of never, auto, always", tool.Background)
	}
	if tool.Yield < 0 {
		return errors.New("yield cannot be negative")
	}
	if tool.Yield > int(maxProgramTimeout/time.Second) {
		return fmt.Errorf("yield cannot exceed %d seconds", int(maxProgramTimeout/time.Second))
	}
	if tool.Yield > 0 && tool.Background == BackgroundAlways {
		return errors.New("yield applies to foreground calls and cannot be combined with background always")
	}
	if tool.Yield > 0 && time.Duration(tool.Yield)*time.Second >= tool.timeout() {
		return errors.New("yield must be shorter than the effective timeout")
	}
	if tool.Detach && tool.Background == BackgroundNever && tool.Yield == 0 {
		return errors.New("detach requires background auto/always or a positive yield")
	}
	if err := validateProgramEnv(tool.Env); err != nil {
		return err
	}
	tool.Env = maps.Clone(tool.Env)
	return nil
}

func normalizeProgramSchemas(raw jsontext.Value, addBackground bool) (jsontext.Value, jsontext.Value, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = jsontext.Value(`{"type":"object"}`)
	}
	var schema map[string]jsontext.Value
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, nil, fmt.Errorf("parameters must be a JSON Schema object: %w", err)
	}
	if schema == nil {
		return nil, nil, errors.New("parameters must be a JSON Schema object")
	}
	if kind, exists := schema["type"]; exists {
		var name string
		if err := json.Unmarshal(kind, &name); err != nil || name != "object" {
			return nil, nil, errors.New("parameters must have type object")
		}
	} else {
		schema["type"] = jsontext.Value(`"object"`)
	}
	parameters, err := json.Marshal(schema, json.Deterministic(true))
	if err != nil {
		return nil, nil, fmt.Errorf("normalize parameters: %w", err)
	}
	if !addBackground {
		return parameters, slices.Clone(parameters), nil
	}

	var properties map[string]jsontext.Value
	if rawProperties := schema["properties"]; len(rawProperties) != 0 {
		if err := json.Unmarshal(rawProperties, &properties); err != nil {
			return nil, nil, fmt.Errorf("decode parameters: %w", err)
		}
	}
	if _, exists := properties[programBackgroundArg]; exists {
		return nil, nil, errors.New("background auto adds a background parameter and parameters already declares one")
	}
	if properties == nil {
		properties = make(map[string]jsontext.Value)
	}
	properties[programBackgroundArg] = jsontext.Value(`{"type":"boolean","description":"Return a job id immediately and keep the tool running through a durable worker. Use it only when this reply does not need the result."}`)
	schema["properties"], err = json.Marshal(properties, json.Deterministic(true))
	if err != nil {
		return nil, nil, fmt.Errorf("normalize parameter properties: %w", err)
	}
	inputSchema, err := json.Marshal(schema, json.Deterministic(true))
	if err != nil {
		return nil, nil, fmt.Errorf("normalize model-visible parameters: %w", err)
	}
	return parameters, inputSchema, nil
}

func validateProgramEnv(environment map[string]string) error {
	for name := range environment {
		switch {
		case strings.TrimSpace(name) == "" || strings.ContainsRune(name, '='):
			return fmt.Errorf("env name %q is not a variable name", name)
		case strings.IndexByte(name, 0) >= 0:
			return fmt.Errorf("env name %q contains a NUL byte", name)
		case name == "HOME" || name == "TMPDIR":
			return fmt.Errorf("env %s is managed by the execution environment", name)
		case strings.HasPrefix(name, "SK_INTERNAL_"):
			return fmt.Errorf("env %s is reserved", name)
		}
		if strings.IndexByte(environment[name], 0) >= 0 {
			return fmt.Errorf("env %s contains a NUL byte", name)
		}
	}
	return nil
}

func (tool ProgramTool) timeout() time.Duration {
	if tool.Timeout <= 0 {
		return defaultProgramTimeout
	}
	return time.Duration(tool.Timeout) * time.Second
}

// DescribeProgramTools builds catalog entries without consulting PATH or the
// filesystem. The placeholder runners are a defensive backstop: callers must
// replace selected entries with ResolveProgramTools results before publishing
// them to a runtime.
func DescribeProgramTools(declarations []ProgramTool) ([]ProgramToolDescriptor, error) {
	described := make([]ProgramToolDescriptor, 0, len(declarations))
	for _, declaration := range declarations {
		if err := declaration.normalize(); err != nil {
			return nil, fmt.Errorf("tool %s: %w", strings.TrimSpace(declaration.Name), err)
		}
		name := declaration.Name
		described = append(described, ProgramToolDescriptor{
			Tool: programAgentTool(declaration, func(context.Context, string) (agent.ToolOutput, error) {
				return agent.ToolOutput{}, fmt.Errorf("program tool %q was not bound to an executable", name)
			}),
			CanBackground: declaration.Background != BackgroundNever || declaration.Yield > 0,
		})
	}
	return described, nil
}

func programAgentTool(declaration ProgramTool, run func(context.Context, string) (agent.ToolOutput, error)) agent.Tool {
	return agent.Tool{
		Spec: model.ToolSpec{
			Name:         declaration.Name,
			Description:  declaration.Description,
			InputSchema:  slices.Clone(declaration.inputSchema),
			ParallelSafe: declaration.ParallelSafe,
		},
		Run: run,
	}
}

// ResolveProgramTools resolves every executable now and produces ordinary
// agent tools. Name collisions are deliberately left to the complete catalog
// validation performed by app.Open.
func (manager *ProcessManager) ResolveProgramTools(declarations []ProgramTool) ([]ResolvedProgramTool, error) {
	resolved := make([]ResolvedProgramTool, 0, len(declarations))
	for _, declaration := range declarations {
		if err := declaration.normalize(); err != nil {
			return nil, fmt.Errorf("tool %s: %w", strings.TrimSpace(declaration.Name), err)
		}
		program, argv0, err := manager.resolveProgram(declaration.Command[0])
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", declaration.Name, err)
		}
		envNames := make([]string, 0, len(declaration.Env))
		for name := range declaration.Env {
			envNames = append(envNames, name)
		}
		slices.Sort(envNames)
		snapshot := agent.ProgramToolSnapshot{
			Name:             declaration.Name,
			Program:          program,
			Command:          slices.Clone(declaration.Command),
			Workdir:          declaration.Workdir,
			Timeout:          declaration.timeout().String(),
			ParallelSafe:     declaration.ParallelSafe,
			Background:       string(declaration.Background),
			Detach:           declaration.Detach,
			EnvironmentNames: envNames,
		}
		if declaration.Yield > 0 {
			snapshot.Yield = (time.Duration(declaration.Yield) * time.Second).String()
		}
		declaration := declaration
		resolved = append(resolved, ResolvedProgramTool{
			Tool:          programAgentTool(declaration, manager.programRunner(declaration, program, argv0)),
			Snapshot:      snapshot,
			CanBackground: declaration.Background != BackgroundNever || declaration.Yield > 0,
		})
	}
	return resolved, nil
}

func (manager *ProcessManager) resolveProgram(name string) (string, string, error) {
	policy := manager.access.snapshot()
	if !strings.ContainsRune(name, filepath.Separator) && !strings.ContainsRune(name, '/') {
		found, err := exec.LookPath(name)
		if err != nil {
			return "", "", fmt.Errorf("program %q is not on PATH: %w", name, err)
		}
		argv0 := found
		if !filepath.IsAbs(argv0) {
			if abs, absErr := filepath.Abs(argv0); absErr == nil {
				argv0 = abs
			}
		}
		resolved, err := resolveExistingExecutable(found)
		if err != nil {
			return "", "", fmt.Errorf("program %q: %w", name, err)
		}
		if policy.protection.Protects(resolved) {
			return "", "", fmt.Errorf("program %q is protected", name)
		}
		return resolved, argv0, nil
	}
	resolved := name
	argv0 := name
	if !filepath.IsAbs(resolved) {
		absolute, _, info, err := policy.workspaceOnly().resolveExistingPath(resolved, true)
		if err != nil {
			return "", "", fmt.Errorf("program %q: %w", name, err)
		}
		if info.IsDir() {
			return "", "", fmt.Errorf("program %q is a directory", name)
		}
		resolved = absolute
		if lexical, _, pathErr := policy.workspaceOnly().resolvePath(name); pathErr == nil {
			argv0 = lexical
		} else {
			argv0 = absolute
		}
	} else {
		// Resolve existing symlinks before cleaning so a symlink directory
		// followed by ".." keeps kernel path traversal semantics.
		target, err := resolveExistingExecutable(resolved)
		if err != nil {
			return "", "", fmt.Errorf("program %q: %w", name, err)
		}
		resolved = target
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", "", fmt.Errorf("program %q: %w", name, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return "", "", fmt.Errorf("program %q is not executable", name)
	}
	if policy.protection.Protects(resolved) {
		return "", "", fmt.Errorf("program %q is protected", name)
	}
	return resolved, argv0, nil
}

func resolveExistingExecutable(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(resolved) {
		resolved, err = filepath.Abs(resolved)
		if err != nil {
			return "", err
		}
		resolved, err = filepath.EvalSymlinks(resolved)
		if err != nil {
			return "", err
		}
	}
	return filepath.Clean(resolved), nil
}

func validateProgramArguments(raw string) ([]byte, error) {
	normalized, err := model.NormalizeToolArguments(raw)
	return []byte(normalized), err
}

func takeProgramBackground(raw []byte) ([]byte, bool, error) {
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false, fmt.Errorf("invalid tool arguments: %w", err)
	}
	value, exists := fields[programBackgroundArg]
	if !exists {
		return raw, false, nil
	}
	var background bool
	if err := json.Unmarshal(value, &background); err != nil {
		return nil, false, errors.New("invalid tool arguments: background must be true or false")
	}
	delete(fields, programBackgroundArg)
	trimmed, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return nil, false, err
	}
	return trimmed, background, nil
}

func (manager *ProcessManager) programRunner(declaration ProgramTool, program, argv0 string) func(context.Context, string) (agent.ToolOutput, error) {
	return func(ctx context.Context, raw string) (agent.ToolOutput, error) {
		arguments, err := validateProgramArguments(raw)
		if err != nil {
			return agent.ToolOutput{}, err
		}
		background := declaration.Background == BackgroundAlways
		if declaration.Background == BackgroundAuto {
			arguments, background, err = takeProgramBackground(arguments)
			if err != nil {
				return agent.ToolOutput{}, err
			}
		}
		if err := ctx.Err(); err != nil {
			return agent.ToolOutput{}, err
		}
		job, err := manager.start(processSpec{
			readOnlyPaths:  agent.ToolReadOnlyPaths(ctx),
			command:        declaration.Name,
			timeout:        declaration.timeout(),
			origin:         processOriginModel,
			sessionID:      agent.ToolSessionID(ctx),
			stdin:          bytes.NewReader(arguments),
			separateStderr: true,
			supervised:     background || declaration.Detach,
			detach:         declaration.Detach,
			environment:    declaration.Env,
			prepare: func(policy *filesystemPolicy) (string, error) {
				workdir, display, info, err := policy.workspaceOnly().resolveExistingPath(declaration.Workdir, true)
				if err != nil {
					return "", fmt.Errorf("prepare configured workdir %q: %w", filepath.Clean(declaration.Workdir), err)
				}
				if !info.IsDir() {
					return "", fmt.Errorf("configured workdir %q is not a directory", display)
				}
				return workdir, nil
			},
			build: func(policy *filesystemPolicy, workdir string) (*exec.Cmd, error) {
				if policy.protection.contains(program) || policy.protection.contains(argv0) {
					return nil, fmt.Errorf("configured program %q is protected", program)
				}
				argv := append([]string{argv0}, declaration.Command[1:]...)
				return sandboxedProgramCommand(program, argv, workdir, policy.processBoundary(manager.currentToolHome()), declaration.Env)
			},
		})
		if err != nil {
			return agent.ToolOutput{}, fmt.Errorf("%s: %w", declaration.Name, err)
		}
		if background {
			return manager.result(job, jobResultOptions{managed: true})
		}
		var yielded <-chan time.Time
		var timer *time.Timer
		if declaration.Yield > 0 {
			timer = time.NewTimer(time.Duration(declaration.Yield) * time.Second)
			defer timer.Stop()
			yielded = timer.C
		}
		select {
		case <-job.done:
			return manager.completedProgramResult(job, declaration.Name)
		case <-yielded:
			job.mu.Lock()
			job.joinRequired = true
			job.mu.Unlock()
			select {
			case <-job.done:
				return manager.completedProgramResult(job, declaration.Name)
			default:
			}
			return manager.result(job, jobResultOptions{outputLimit: defaultCommandPreview, managed: true})
		case <-ctx.Done():
			_, _ = manager.stop(context.Background(), job.id, "tool call cancelled")
			manager.forget(job)
			return agent.ToolOutput{}, ctx.Err()
		}
	}
}

func (manager *ProcessManager) completedProgramResult(job *processJob, name string) (agent.ToolOutput, error) {
	launchFailure := manager.programLaunchFailure(job)
	if !job.snapshot().supervised {
		manager.forget(job)
	}
	output, err := manager.result(job, jobResultOptions{outputLimit: maxJobReadBytes})
	if launchFailure != "" {
		err = errors.Join(err, fmt.Errorf("%s: %s", name, launchFailure))
	}
	return output, err
}

func (manager *ProcessManager) programLaunchFailure(job *processJob) string {
	state := job.snapshot()
	if state.status == ProcessNotStarted {
		return strings.TrimSpace(state.errText)
	}
	if state.scope == "" || state.exitCode == nil || *state.exitCode != 126 {
		return ""
	}
	var stderr processOutput
	if state.supervised {
		_, stderrDiscarded := manager.durableStreamDiscarded(job)
		stderr = readDurableTail(filepath.Join(job.jobDir, jobStderrFile), processFailureTailSize, stderrDiscarded > 0)
		if stderr.readErr != nil {
			// The ordinary output read reports this separately from launch errors.
			return ""
		}
	} else if job.errLog != nil {
		stderr = job.errLog.snapshot(processFailureTailSize)
	} else {
		return ""
	}
	message := strings.TrimSpace(string(stderr.data))
	for _, prefix := range []string{
		"filesystem boundary:", "filesystem boundary exec ",
		"sandbox-exec:",
	} {
		if strings.HasPrefix(message, prefix) {
			return message
		}
	}
	return ""
}

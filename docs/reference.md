# Skot user reference

For installation and a quick start, see the [README](../README.md).

## Invocation

```text
sk [flags] [prompt...]
sk [flags] resume
sk [flags] resume <id-or-prefix> [prompt...]
sk [flags] update
sk [flags] -- [prompt...]
```

With no prompt and a terminal attached, `sk` opens a new persistent
interactive session. A prompt supplied as arguments or through stdin runs once
without the interactive screen. Bare `resume` selects the latest session for
the current workspace; an ID or unambiguous prefix selects a particular one.

`sk update` installs a newer stable GitHub release for the current platform
after verifying its SHA-256 checksum. Existing processes continue with the old
version until restarted. Development builds cannot update themselves.

Use `--` when prompt text could otherwise be parsed as a flag or begins with a
reserved command name such as `resume` or `update`:

```sh
sk -- "-review the command-line parser"
sk -- resume this discussion
```

### CLI flags and environment variables

Command-line flags override their corresponding environment variables.
Durations use Go syntax such as `30s`, `5m`, or `1h30m`.

| Flag | Environment | Meaning |
| --- | --- | --- |
| `-model provider/model` | `SK_MODEL` | Select a model. Default: `deepseek/deepseek-flash`. |
| `-reasoning-effort value` | `SK_REASONING_EFFORT` | Set a reasoning effort supported by the model and provider. Use `default` to leave it to the provider. |
| `-model-api api` | `SK_MODEL_API` | Override the protocol with `chat_completions`, `responses`, `anthropic_messages`, or `gemini`. |
| `-base-url url` | `SK_BASE_URL` | Override the provider API base URL. |
| `-context-window tokens` | — | Override model context metadata; `0` uses route metadata. |
| `-retry-budget duration` | `SK_RETRY_BUDGET` | Total time allowed for one model request, including generation, retries, and delays. Default: `30m`. |
| `-stream-idle-timeout duration` | `SK_STREAM_IDLE_TIMEOUT` | Maximum time without incoming bytes in a model stream. Default: `5m`. |
| `-max-tool-iterations n` | `SK_MAX_TOOL_ITERATIONS` | Maximum rounds of tool calls in one run. Default: `unlimited` in interactive sessions, `512` for one-shot runs and child agents. |
| `-system-prompt text` | `SK_SYSTEM_PROMPT` | Replace the built-in system instructions. An empty value disables system and project instructions; `{{workspace_root}}` inserts the workspace root. |
| `-system-prompt-file path` | `SK_SYSTEM_PROMPT_FILE` | Read system instructions from a file. It cannot be combined with `-system-prompt`. |
| `-root path` | `SK_ROOT` | Workspace directory. Relative tool paths start here. Default: current directory. |
| `-tools name` | `SK_TOOLS` | Select the tool set available to the model. Default: `default`. |
| `-tools-file path` | `SK_TOOLS_FILE` | Load custom program tool definitions. Default: `tools.json` in the Skot data directory. |
| `-scope value` | `SK_SCOPE` | Choose where the model's tools can access files: `workspace` or `machine`. Default: `workspace`. |
| `-add-dir path` | — | Add a directory tree to `workspace` scope. Repeat the flag to add more than one. |
| `-protect-path path` | — | Hide a path from model-owned tools for this run. Repeat the flag to protect more than one. |
| `-skill name-or-path` | — | Select an installed skill for a one-shot request by name or absolute `SKILL.md` path. Repeatable. |
| `-home path` | `SK_HOME` | Select the Skot data directory. Default: `~/.skot`. |
| `-journal path` | — | Use an explicit JSONL session journal. |
| `-save-session` | — | Retain a one-shot invocation as a resumable managed session. |
| `-json` | — | Write the answer, usage, and status as one JSON object to stdout. |
| `-v` | — | Show attempts, retries, tool activity, maintenance, status, and final token usage on stderr. |
| `-version` | — | Print the version and exit. |

`SK_COLOR=always|never` overrides automatic styled-output detection.
`NO_COLOR` disables styling. `TERM=dumb` (or an unset `TERM`) disables
automatic styling, the interactive screen, and live one-shot progress; `CI`
disables live one-shot progress.

### Which settings are used?

Interactive sessions choose the model and reasoning effort in this order:

1. Command-line flags, then environment variables.
2. The saved session's selection, when resuming.
3. Preferences saved for the current workspace.
4. The last selection made in any workspace.
5. Skot's defaults.

Runs without the interactive screen ignore interactive preferences. New runs,
including `-save-session`, use flags, environment variables, and defaults.
Resuming can also restore the session's model and reasoning effort. Tool sets
and filesystem access are chosen from the current flags, environment, and
configuration.

With `-journal`, an existing journal can restore its saved model selection;
a new or empty journal starts with the settings for a new run.

## Models and credentials

Models are addressed as `provider/model`. Use `/model` interactively to see
the currently available route list and switch models. You can also enter any
`provider/model`; Skot asks for missing route details in the UI.

| Provider | Credential |
| --- | --- |
| DeepSeek | `DEEPSEEK_API_KEY` |
| Anthropic | `ANTHROPIC_API_KEY` |
| Google Gemini | `GEMINI_API_KEY` |
| OpenAI | `OPENAI_API_KEY` |
| ChatGPT subscription (`openai-codex`) | Browser login with `/login openai-codex` |
| OpenRouter | `OPENROUTER_API_KEY` |
| OpenCode Go | `OPENCODE_API_KEY` |
| Ollama | None; defaults to the local OpenAI-compatible endpoint |

`openai-codex/` models use your ChatGPT subscription's Codex allowance at a fixed endpoint.
`openai/` models use a separately billed API key.

Interactive `/login [provider]` saves credentials in the private store;
`/logout [provider]` removes them. An environment variable takes precedence over
a stored API key.

Web tools use separate credentials:

| Service | Credential | Capability |
| --- | --- | --- |
| Keenable | `KEENABLE_API_KEY` (optional) | Web search and fetch |
| Tavily | `TAVILY_API_KEY` | Web search |
| Exa | `EXA_API_KEY` | Web search and fetch |
| Firecrawl | `FIRECRAWL_API_KEY` | Web fetch |

Keenable is the default search provider and the first fetch backend. Without a
key, Skot uses Keenable's public endpoints and their shared per-IP limits.
`/login keenable` or the environment variable switches both operations to the
account's allowance. If Keenable fails, Skot tries the other configured
providers. For fetching, it can also download the page directly, subject to
its size and time limits.

## Data directory and configuration

Skot uses `~/.skot` by default. `SK_HOME` and `-home` select another data
directory. It contains:

- `config.json` — global configuration: proxy, custom tool sets, child-model
  allowlist, and protected paths;
- `models.json` — custom providers, models, and overrides of the built-in catalog;
- `interactive.json` — UI state and interactive preferences managed by Skot;
- `store.bin` — credentials managed by `/login` and `/logout`;
- `tools.json` — the default custom program tool catalog;
- `sessions/` — managed session journals and child-agent state.

A missing data directory is created with mode `0700`; an existing
`-home`/`SK_HOME` directory keeps its mode. Skot-managed state files are created
with mode `0600`. Session journals contain conversation and workspace data and
should also be treated as private.

Commands run by the model in `workspace` scope get a separate home directory
for each workspace. On Linux these directories live under
`$XDG_CACHE_HOME/skot/tool-home`, or `$HOME/.cache/skot/tool-home` if
`XDG_CACHE_HOME` is unset. Changing `-home` or `SK_HOME` does not move this cache;
set `XDG_CACHE_HOME` too if a Linux CI job needs its own command home.

Skot does not clean up these directories automatically. You can remove a
workspace's cache once all Skot processes and jobs for that workspace have
stopped.

For example:

```json
{
  "tool_sets": {
    "delegate": ["read", "grep", "glob", "edit", "write", "bash", "job", "agent"]
  },
  "agent_models": ["deepseek/deepseek-flash"],
  "protected_paths": [".env", "~/.ssh"]
}
```

| Field | Meaning |
| --- | --- |
| `proxy` | Proxy URL for Skot's HTTP requests, except direct page fetching. Empty uses environment settings; `NO_PROXY` applies. |
| `tool_sets` | Named lists of tools. A custom definition replaces a built-in set with the same name. |
| `agent_models` | Models the optional `agent` tool can choose instead of the parent's model. |
| `protected_paths` | Paths hidden from the model's file tools and commands. Empty by default. |

Interface preferences are shared across workspaces.
Workspace-specific model, reasoning effort, tool set, and filesystem settings
(scope, added directories, and protected paths) are remembered per canonical
workspace path. Symlink aliases share preferences, while separate clones and
worktrees do not. Skot manages these preferences in `interactive.json`;
headless runs do not read them.

### Custom providers and models

`models.json` lets you add models to `/model` or override individual catalog
settings. Use the built-in provider name for a gateway to that provider. Give
a service with partial API support its own name, even if it accepts the same
model IDs.

```json
{
  "providers": {
    "openai": {"base_url": "https://gateway.example/v1", "request_encoding": "gzip"},
    "opencode-go": {"base_url": "https://gateway.example/go/v1"},
    "my-router": {
      "base_url": "https://router.example/v1",
      "api": "chat_completions",
      "api_key_env": "MY_ROUTER_API_KEY",
      "models": {
        "vendor/model-a": {"context_window": 1000000, "compact_at": 600000}
      }
    }
  }
}
```

When the model and protocol match the built-in catalog, changing `base_url`
or using `-base-url` preserves the model's settings, including token limits
and how it carries reasoning across tool calls. If the catalog has no context
window for that model and protocol, Skot assumes 131,072 tokens at a custom
URL unless you set `context_window`. For `opencode-go`, Skot uses one gateway URL
for all protocols.

A new base URL defaults to uncompressed JSON. Set `request_encoding` to
`gzip` or `zstd` if the endpoint accepts compressed requests.

A new provider needs `base_url` and `api`. For example,
`sk -model my-router/vendor/model-a` sends `vendor/model-a` as the model ID.
If a gateway or service uses a separate key, set `api_key_env` to the name of
its environment variable. You can also save a key with `/login my-router` or
use `"auth": "none"` for a service without authentication.

Optional model overrides are `name`, `api`, `context_window`,
[`compact_at`](#context-management), `max_output_tokens` (requested output
limit), `image_input`, and `reasoning_efforts` (menu choices). Command-line
overrides take precedence.

## Sessions and interactive use

Starting `sk` interactively saves the conversation automatically. A one-shot
run is kept if you use `-save-session` or `-journal`, or if it creates a child
agent or leaves background work running. Other one-shot conversations are
discarded after normal completion.

A one-shot run limited to built-in tools that cannot start processes or child
agents keeps its conversation in memory. Other one-shot runs may write a
temporary journal under `SK_HOME` while they work.

```sh
sk -save-session "fix the failing tests"
sk resume
sk resume 0f3a
sk resume 0f3a "continue the fix"
```

Session selection is scoped to the canonical workspace path. A short ID may be
used when it identifies exactly one session. Bare `resume` chooses the most
recent session for that workspace.

### Interactive commands

| Command | Action |
| --- | --- |
| `/help` | Show keyboard shortcuts. |
| `/clear` | Start a new session. |
| `/resume [id-or-prefix]` | Choose or resume a previous session. |
| `/login [provider]` | Sign in to a provider or service. |
| `/model [provider/model]` | List or switch models. |
| `/tools [name]` | Show or switch the active tool set. |
| `/skills [clear]` | Search local skills, or remove all attached skills from the current conversation. |
| `/scope [workspace|machine]` | Show or change the filesystem scope, added directories, and protected paths. |
| `/theme [auto|light|dark]` | Show or persist the interactive terminal theme. Default: `auto`, which asks the terminal for its background colour and falls back to `dark` when there is no answer. Set `light` or `dark` explicitly if your terminal filters that query. |
| `/display [compact|detailed|full]` | Show or persist transcript detail. Default: `compact`. |
| `/status` | Show session settings, next-request context estimate, cumulative session usage (including retries and compaction), provider-reported costs, and cached `openai-codex` subscription limits. |
| `/compact` | Summarize older conversation history while retaining recent work. |
| `/logout [provider]` | Remove stored credentials. |
| `/exit`, `/quit`, `/q` | Exit Skot. |

`! command` runs a shell command and includes its result in the conversation.
`!! command` runs it privately. Both are user-owned commands and therefore use
the user's normal environment and filesystem permissions rather than the
model-owned filesystem scope.

Skot loads applicable `AGENTS.md` instructions from the workspace root down
to the current directory. Changes take effect when starting or resuming a
session, or after compaction; ordinary turns reuse the loaded instructions.

### Skills

Skot reads packages in the [Agent Skills format](https://agentskills.io/specification)
from `.agents/skills` under the workspace root and `skills` under its data
directory (`~/.skot/skills` by default). Project skills take precedence over
user skills with the same name.

Skills are selected explicitly with `/skills`, `$name` references anywhere in a
request, or `-skill name` for one-shot requests. `$"/absolute/path/SKILL.md"`
selects a specific package from these directories. References in code or escaped
as `\$name` are ordinary text.

Selected instructions stay in the conversation across compaction and resume.
Supporting files outside the workspace remain readable while the skill is
installed and not protected. `/skills clear` removes the attached instructions
and this extra access.

`user-invocable: false` excludes a skill from manual use. Fields such as
`allowed-tools`, `model`, and `hooks` are not applied.

## Tools and tool sets

Built-in file tools follow the current filesystem scope. Reads and searches
have output limits; truncated results include a notice. File updates are
written atomically. See [Filesystem access](#filesystem-access) for path rules.

`read` handles UTF-8 text and images. For text, `offset` selects the starting
line and `limit` caps the number of lines. Lines start at 1. Negative offsets
count from the end.
Images are reduced to at most 2000 pixels on the longer side before delivery.

| Tool set | Tools |
| --- | --- |
| `default` | `read`, `grep`, `glob`, `edit`, `write`, `bash`, `job`, `web_fetch`, `web_search` |
| `edit` | `read`, `ls`, `grep`, `glob`, `edit`, `write`, `web_fetch`, `web_search` |
| `read-only` | `read`, `ls`, `grep`, `glob`, `web_fetch`, `web_search` |
| `none` | — |

`web_fetch` and `web_search` access the public web with size and time limits.
A custom tool set lists all the tools to enable; it replaces a built-in set
with the same name.

On Linux, `default` also includes `ls` whenever protected paths are configured.
This lets the model list directories that Bash cannot list under that policy.
Custom tool sets are used as written.

### Child agents

Add `agent` to a custom tool set to enable child agents:

```json
{
  "tool_sets": {
    "delegate": ["read", "grep", "glob", "edit", "write", "bash", "job", "agent"]
  },
  "agent_models": ["deepseek/deepseek-flash"]
}
```

The parent can start, continue, inspect, wait for, or stop child agents.
Children share the workspace and use the parent's model by default. Each starts
with a fresh conversation and only the built-in read-only tools; children
cannot create more agents. `agent_models` lists alternative models the parent
may choose for a child. Omit it to use only the parent's model.

Up to four children run concurrently. Their journals live under the parent
session, stay out of the normal session picker, and remain available after the
parent is resumed. A clean exit cancels unfinished child runs without discarding
their history; it does not leave model calls detached in another process.

### Custom program tools

Skot loads `tools.json` from its data directory, or another file selected by
`-tools-file`. A minimal catalog is:

```json
{
  "tools": [
    {
      "name": "go_test",
      "description": "Run the Go test suite",
      "command": ["go", "test", "./..."],
      "parameters": {
        "type": "object",
        "additionalProperties": false
      },
      "timeout": 600
    }
  ]
}
```

The executable receives one JSON object on stdin. Its stdout is returned to the
model; non-empty stderr is captured separately and appended under a `stderr:`
header. A configured tool is visible only when the active tool set names it.
Skot validates the declaration at startup and resolves its executable when that
tool set is activated.

| Field | Meaning |
| --- | --- |
| `name` | Required tool name: starts with a letter and contains only letters, digits, and underscores. |
| `description` | Required model-facing description. |
| `command` | Required executable and fixed arguments. |
| `parameters` | Optional JSON Schema for the object sent to stdin. By default, any object is accepted. |
| `timeout` | Hard timeout in seconds. Default: `600`; maximum: `3600`. |
| `workdir` | Working directory relative to the workspace root. |
| `env` | Environment overlay. `HOME`, `TMPDIR`, and `SK_INTERNAL_*` are reserved. |
| `parallel_safe` | Allows parallel calls when true. |
| `background` | `never` (default), `auto` (adds a model-visible boolean), or `always`. |
| `yield` | Seconds to wait for a foreground result before returning a managed job. |
| `detach` | Allow managed work to survive a clean Skot exit. Requires background capability or a positive yield. |

Any tool set containing `bash` or a background-capable program tool must also
contain `job`, so the model can observe and stop work it starts.

## Processes and jobs

Short Bash commands run in the foreground. A command still running after about
ten seconds returns a job ID so the model can inspect, wait for, or stop it.

Processes that a model's Bash command leaves running, for example with `&` or
`nohup`, remain part of its job until they exit, and whatever ends the job ends
them too.

Explicit background Bash and background or detached program tools use a
separate worker that owns their timeout, bounded log, and final result.
Background Bash jobs and detached program tools keep running after Skot exits
until they finish, are stopped, or reach their timeout; the model can start
background Bash work without a time limit. A clean exit stops other jobs.
Resuming the session adopts worker jobs that are still running, including
ones left behind when Skot exited unexpectedly. When Skot exits with such work
still running, it lists the work before the resume command; a one-shot run
that leaves work running also retains its session automatically.

Job supervision uses Unix process groups, not a container boundary. A
descendant that leaves its group may escape later observation and stopping; use
an outer container when whole-process-tree containment matters.

## Context management

As a conversation grows, Skot shortens older tool results or summarizes
earlier work. It keeps your messages and selected instructions for the
current task. Use `/compact` between runs to request a summary.

The default threshold for automatic compaction is 400,000 input tokens
(245,000 for GPT Astra and 750,000 for DeepSeek). To change it for a model,
set `compact_at` in [`models.json`](#custom-providers-and-models). Skot
may compact sooner on models with smaller context windows.

`/status` shows the estimated input size of the next request. At 100%,
you've reached the compaction threshold. The model may still have room
for a larger request.

`-context-window` overrides missing or incorrect route metadata.
`-max-tool-iterations` limits repeated rounds of tool calls. Interactive
sessions have no default limit; one-shot runs and child agents default to `512`.
When a limit is reached, Skot asks the model for a final answer with tools
disabled.

## Filesystem access

Tools run without asking for confirmation. You control their access through
four settings:

- a tool set decides which tools the model can use;
- the scope controls access for both file tools and commands run by the model;
- added directories can extend `workspace` scope without selecting `machine`;
- protected paths hide named trees under either scope.

Skot checks paths for built-in file tools and uses operating-system restrictions
for commands run by the model when the selected settings require them.
These restrictions do not filter network access or make hostile code safe to run.
Use a dedicated container or virtual machine when the model or the code it runs
is untrusted. User-owned `!` and `!!` commands intentionally use the user's
ordinary environment and filesystem permissions.

### Filesystem scopes

- `workspace` (default) limits built-in file tools and model-owned processes to
  the workspace and any added directories, with read access to selected skill
  directories. Processes also receive required runtime files and a disposable
  per-workspace tool home;
- `machine` lets explicit built-in file paths and model-owned processes reach
  the surrounding filesystem, minus any explicit protected paths. Inside a
  container, “machine” means that container's filesystem boundary, not the host
  filesystem.

Content exposed to model-owned tools may be included in requests to the selected
model provider. `read-only` prevents writes and command execution; it is not a
confidentiality boundary for readable data.

An absolute path inside the workspace or an added directory is valid in
`workspace` scope. Relative paths always start at the workspace, so
`../sibling` needs `machine` scope unless that sibling was added explicitly.
Changing the filesystem scope, added directories, or protected paths affects
new file-tool calls and process launches; calls and processes already running
are unchanged.

`workspace` uses a minimal environment, sets `HOME` to the disposable tool
home, and keeps `TMPDIR` inside it. `machine` preserves the ambient environment
and ordinary `HOME`. In both scopes Skot removes its own settings and known
provider-key variables from model-owned process environments. This filtering
reduces accidental disclosure through output and logs; it is not a credential
boundary.

Process launches in `workspace` always require a platform filesystem backend.
In `machine`, they require one only when protected paths are configured.
Built-in file tools enforce their path policy independently. Skot verifies any
required process boundary before use and stops rather than silently widening
access if it is unavailable or ineffective. On Linux, installed boundaries
require Landlock ABI V3; macOS uses Seatbelt.

### Added directories

Use repeatable `-add-dir` flags to make directories outside the workspace
available under `workspace` scope:

```sh
sk -add-dir ../shared -add-dir /tmp/generated "update the project"
```

An added directory must already exist. Absolute paths are used directly, `~/`
is relative to the user's real home, and other paths are relative to the
workspace root. A protected path always wins where it overlaps an added
directory.

Directories passed with `-add-dir` last for one run. Directories added through
`/scope` are remembered for that workspace.

### Protected paths

`protected_paths` is empty by default. The Skot data directory is not protected
automatically: add `~/.skot` explicitly if it should be hidden, just like any
other sensitive directory. Values in `config.json` apply to every run using that
data directory, repeatable `-protect-path` flags protect for one run, and paths
protected through `/scope` are remembered for that workspace.

```json
{
  "protected_paths": ["~/.skot", "~/.ssh", "~/.aws", ".env"]
}
```

Absolute paths are used directly, `~/` is relative to the user's real home,
and other paths are relative to the workspace root.

Protection applies in either scope to built-in file tools, model-owned Bash,
and program tools. A configured executable or workdir cannot be inside a
protected tree. Symlink aliases do not bypass protection, and protected entries
are omitted from listings and searches.

On Linux, if a protected path is inside an otherwise writable directory, Bash
and program tools cannot list that directory or create entries directly in it.
Built-in file tools do not have this limitation.

## Scripts and unattended runs

A prompt is read from arguments, or from stdin when no prompt argument is
present. Arguments take precedence: Skot does not append piped input to them.
Send the instruction and its input together through stdin:

```sh
sk "review this change"
{
  printf 'Review this patch:\n\n'
  git diff
} | SK_TOOLS=read-only sk
```

Capable styled terminals show live text and tool activity unless `-v` or `CI`
is set. Otherwise stdout contains only the final answer; diagnostics, resume
hints, and verbose events go to stderr. `-retry-budget`,
`-stream-idle-timeout`, and `-max-tool-iterations` limit retries, stalled
streams, and repeated tool calls.

### JSON output

`-json` writes one JSON object to stdout with the answer, total token usage,
and completion status for the run. It covers the whole task, including retries
and tool calls. The `version` field identifies the output format. For example
(the detailed `accounting` field is omitted here):

```json
{
  "version": 1,
  "reply": "The tests pass.",
  "usage": {
    "input_tokens": 1200,
    "cached_input_tokens": 800,
    "output_tokens": 90,
    "reasoning_tokens": 40,
    "total_tokens": 1290
  },
  "status": "completed",
  "duration_ms": 2450,
  "model": "deepseek/deepseek-flash",
  "reasoning_effort": "high",
  "tool_set": "read-only",
  "system_prompt": "default",
  "model_attempts": 1,
  "run_id": "run_...",
  "session_id": "session_..."
}
```

The stable fields are `version`, `reply`, `usage`, `status`,
`duration_ms`, `model`, `reasoning_effort`, `tool_set`, `system_prompt`, and
`model_attempts`. `system_prompt` is `default`, `custom`, or `none`. Depending
on how the run ends, the object may also
contain `run_id`, `session_id`, `tool_limit_reached`, `detached_jobs`,
and `error`. A run also includes `accounting`, described below.

### Token usage and provider costs

`usage` adds the known counters from every model attempt in this invocation,
including retries, failed or cancelled calls, and compaction. Cached reads
(`cached_input_tokens`) and cache writes (`cache_write_input_tokens`) are
subsets of `input_tokens`; `reasoning_tokens` is a subset of `output_tokens`.
Do not add these breakdowns to the input or output totals again. Child-agent
sessions have their own accounting.

`accounting.complete` is true when every attempt has final input and output
counts. A false value means the totals may be incomplete, for example after an
interrupted stream or when reading an older session. Optional cache, reasoning,
and cost details can still be absent even when the input and output are known.

For a breakdown, read `accounting.attempts`. Each attempt's `usage.status` is
`unavailable`, `partial`, or `final`; in `usage.tokens`, an absent field is
unknown and an explicit `0` is known zero. A failed call can have final usage,
and a successful answer can have no usage at all. Provider request identifiers
are included when available.

`usage.costs` within each attempt contains provider-reported amounts as decimal
strings. For requests paid with OpenRouter credits, use `account_charge` for
billing. Only BYOK requests can additionally include `upstream_inference`, the
provider-side inference cost in USD, which may be an estimate. Skot keeps these
amounts separate.
Missing cost is unknown, not free. Skot does not estimate charges from tariffs.

### Exit codes

| Code | Meaning |
| ---: | --- |
| `0` | Success. |
| `1` | Other application or runtime failure. |
| `2` | Invalid input or configuration, or incomplete model result. Read the diagnostic before rerunning. |
| `3` | Provider failure. Read the diagnostic to decide whether to retry. |
| `130` | Interrupted or cancelled. |

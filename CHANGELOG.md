# Changelog

All notable changes to the Claude Agent SDK for Go are documented in this file.

## [0.14.0] - 2026-12-30

### Changed
- **Breaking:** rate limit events arrive as `*RateLimitEvent`; they used to be an untyped
  `*SystemMessage`. `RateLimitInfo.ResetsAt` and `OverageResetsAt` are now `*int64` Unix seconds.
- **Breaking:** hook events (`hook_started`, `hook_response`) arrive as `*HookEventMessage`, not
  `*SystemMessage`. The CLI sends them for `SessionStart` and `Setup` hooks even without
  `IncludeHookEvents`, so code that skips system messages now sees them.
- **Breaking:** `PermissionRequestHookSpecificOutput` has `Decision`, the field the CLI reads,
  in place of `PermissionDecision` and `PermissionDecisionReason`.
- An error from an in-process MCP tool handler reaches Claude as an error result it can react to,
  instead of a protocol error.
- **Breaking:** `SandboxIgnoreViolations` is a map from command pattern to violation texts, as the
  CLI expects, and `SandboxSettings.IgnoreViolations` is no longer a pointer.
- `Connect` and `Query` return an error, instead of starting without what was asked for, when
  settings used with a sandbox cannot be loaded, a skill name is invalid, a `json_schema` output
  format has no schema, `McpServers` cannot be encoded, `SystemPrompt` has an unsupported type, or a sandbox sets only the
  unsupported container fields.
- `Skills` allows the `Skill` tool and, when `SettingSources` is nil, loads only the user and
  project settings, as the Python SDK does. **`.claude/settings.local.json` is then not loaded**,
  including its permission rules and hooks; set `SettingSources` to include it.
- A run that ends in an error result, such as `error_max_turns`, delivers the `ResultMessage` and
  then a `*types.ErrorMessage` on a `Query` channel.
- An `AgentDefinition` with an empty, non-nil `Tools` list has no tools; it used to inherit all.
- `SDKMCPServer.HandleMessage` returns nil for a message without an `id`, which is a notification.
  Tool listings always have an `inputSchema`, and use the standard annotation names such as
  `readOnlyHint`.
- `WithSettingSources()` without arguments turns filesystem settings off.

### Deprecated
- `AgentDefinition.ExecutionMode` and `Timeout`: Claude Code has no such settings, and they are
  no longer sent.
- The three `McpServerConnectionStatus` values the CLI never sends.
- `WithSubagentExecution`, `TaskBudget.MaxCostUSD`, and `SandboxSettings.Type`, `Image`, `Volumes`
  and `Env`: Claude Code has no such settings. They are ignored with a warning.

### Fixed
- **Hooks, `CanUseTool` and `Agents` now work with `Query`.** They were silently ignored,
  because `Query` never sent the `initialize` request. **Behavior change:** hooks and
  permission callbacks already passed to `Query` start running, and can block tools.
- `Query` and `Client.Connect` return an error at once when the CLI exits during startup.
  `Connect` used to wait until its context ended, and `Query` closed its channel without an
  error. The handshake is also bounded to 60 seconds (`CLAUDE_CODE_STREAM_CLOSE_TIMEOUT`, in
  milliseconds, raises it).
- CLI failures after startup are reported instead of ending the stream silently, with the exit
  code and the end of stderr.
- `NewClient` no longer modifies the options passed to it, so options with `CanUseTool` can be
  reused.
- `ResultMessage.ModelUsage` and `AssistantMessage.Usage`, `MessageID` and `StopReason` are filled
  in; they were always empty.
- Hook callbacks receive `toolUseID`, which was always nil, and may return `SyncHookJSONOutput` or
  `AsyncHookJSONOutput` as well as a map.
- `AgentDefinition.MaxTurns` reaches the CLI.
- `Client.GetServerInfo` works; it used a request the CLI does not support.
- A permission denial without a message gets a default one, since the API rejects empty content.
- A field of an unexpected type no longer loses a whole assistant, result, task or rate limit
  message.
- In-process MCP servers work in `Query` and `Client`: they answer the MCP handshake and are
  registered with the CLI.
- `WithMcpServers` maps and file paths produce a `--mcp-config` value the CLI accepts.
- `McpStatusResponse.Servers` is filled in; it was always empty.
- `Sandbox`, `Skills` and `SubagentExecution` no longer make the CLI exit with an unknown option.
  The sandbox is sent in `--settings`, merged over the sandbox block of `Settings`; if `Settings`
  is a file, sandboxed commands cannot write to it, and editing it needs approval.
- `OutputFormat` with `type: json_schema` sends the schema, not the wrapper the CLI rejects.
- `ExtraArgs`, `TaskBudget`, adaptive and disabled `Thinking`, `Thinking.Display` and an empty
  `SettingSources` list reach the CLI; they were dropped.
- When the CLI cancels a hook, permission or MCP request, the context of its callback is cancelled
  and no reply is sent. The CLI's `control_cancel_request` and `keep_alive` frames no longer reach
  the message stream.
- A `Resume` value that starts with `-` cannot be read as a CLI option.
- A permission update without a `Destination` is sent with `session`; the CLI ignored every update
  in the reply otherwise.
- Debug logs no longer contain `Settings` and MCP server configuration, which can hold secrets.
- `MaxBudgetUSD` is no longer rounded to cents, which turned small budgets into `0.00`.

### Added
- `types.ErrorMessage`: the last message on a `Query` channel when the CLI failed.
- `Client.Err()`: why the CLI failed, for a `ReceiveResponse` channel that closed without a
  `ResultMessage`.
- `types.ResultError` and `types.IsResultError`: the CLI exited after an error result, such as
  `error_max_turns` or an API failure. It carries the `ResultMessage` and wraps `ProcessError`.
- `ResultMessage.Errors`, `TerminalReason` and `APIErrorStatus`; `ProcessError.Stderr`.
- Task messages carry `Description`, `ToolUseID`, `UUID`, `Usage`, `LastToolName`, `Summary` and
  `OutputFile`, where the CLI sends them.
- `types.MCPInitializeResponse`, `McpServerImplementation`, `McpServerInfo.ServerInfo` and `Scope`,
  and constants for the MCP connection statuses the CLI sends.
- `types.MCPServerWithContext`: tool handlers get a context that is cancelled when the session
  closes.

## [0.13.0] - 2026-10-09

### Changed
- `Query`'s message channel now closes when the CLI exits, not at the first `ResultMessage`.
  A result ends a turn, not necessarily the run: a background subagent that finishes can
  wake the session for follow-up turns, and `Query` used to kill the CLI at the first
  result, so those turns were lost. `Query` now closes the CLI's stdin and lets it finish
  on its own, so the follow-up turns' messages (and their own `ResultMessage`) arrive after
  the first one. With background work this can keep the channel open after the first result,
  up to `CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS` (10 minutes by default); cancel `ctx` to stop
  sooner (matches Python SDK v0.2.160) (#75)

### Fixed
- With hooks or `CanUseTool`, stdin stays open until the CLI reports the session `idle`, so
  follow-up turns after a background subagent can still get control responses instead of
  failing with "Stream closed". The SDK sets `CLAUDE_CODE_SDK_READS_SESSION_STATE=1` (unless
  you set it) to receive the CLI's `session_state_changed` frames, and keeps those frames out
  of the message stream for both `Query` and `Client`; set
  `CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS` to see them. Between turns the wait is bounded by
  `CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS` (`0` for no limit). CLIs that send no session state
  fall back to the first result with no background agent in flight (matches Python SDK
  v0.2.160) (#75)

### Added
- `TaskStartedMessage.TaskType` (e.g. `local_agent`, `local_workflow`, `local_bash`) (#75)

## [0.12.0] - 2026-10-03

### Added
- `ClaudeAgentOptions.VerbatimPrompts` / `WithVerbatimPrompts`: user messages are delivered
  to the CLI exactly as written, with no `@path` file expansion and no slash-command dispatch,
  so untrusted text inlined into a prompt can't trigger file reads or commands. Applies to
  `Query`, `Client.Query` and `Client.QueryWithContent`. Requires Claude Code CLI 2.1.248+;
  older CLIs ignore it (matches Python SDK v0.2.158) (#73)

### Fixed
- `SystemPromptPreset.ExcludeDynamicSections` is now sent to the CLI when using `Client`. The
  field existed but was never forwarded, so setting it had no effect. It now goes in the
  `initialize` request as `excludeDynamicSections`, as in the Python SDK. One-shot `Query`
  doesn't run the initialize handshake yet, so it still ignores the field (#73)

## [0.11.2] - 2026-09-12

### Fixed
- `SystemMessage` keeps the fields a subtype carries outside the known ones. The CLI puts
  them at the top level rather than inside `data` — an `api_retry` reports `attempt`,
  `max_retries`, `error_status` and `error` that way — and they were dropped, so a consumer
  could see that a retry had happened but not why. Unknown top-level keys are merged into
  `Data`; an explicit `data` object still wins (#70)

## [0.11.1] - 2026-09-11

### Fixed
- The message stream now ends when the CLI exits on its own (a crash, an OOM kill, a killed
  process). Only `Stop` used to close it, so `ReceiveResponse` blocked forever after a CLI
  crash and a consumer had no way to notice the CLI was gone (#68)

### Internal
- `middleware/rtk`: tagged switch, the one finding under golangci-lint v2 (#67)
- CI: `actions/setup-go` 4 → 7 (#48), `actions/cache` 3 → 6 (#44),
  `golangci/golangci-lint-action` 3 → 9, which moves the Lint job to golangci-lint v2 (#45)

## [0.11.0] - 2026-09-11

### Fixed
- A CLI stdout line over the buffer limit no longer ends the session. The reader was built
  on `bufio.Scanner`, which stops for good after one oversized line; the oversized message
  is now dropped with a warning and reading continues. The stderr reader, which gave up
  silently on any error (disabling session-not-found detection), recovers the same way (#65)
- `WithMaxBufferSize` now takes effect — the transport always used the default before (#65)
- `Close` no longer reports its own shutdown as `subprocess exited with error (exit code: -1)`;
  a genuine non-zero exit is still reported (#65)
- A `Connect` cancelled by the caller during initialization is no longer logged as two
  ERRORs; the error is still returned (#65)
- A `tool_use_result` sent as a string (a Bash failure, a `<tool_use_error>`, a denied
  permission) no longer fails the whole user message (#63)
- An `error` sent as a string on synthetic assistant messages no longer fails the message (#63)
- Flaky `TestSubprocessCLITransportWrite`: the mock CLI now ignores its arguments and stays
  alive on stdin instead of exiting before the test writes (#64)

### Added
- `UnknownBlock` content block: block types this SDK version does not know (for example the
  `fallback` blocks from model fallback) are preserved with their raw JSON instead of
  failing the message they arrive in (#63)
- `UserMessage.ToolUseResultText` carries the string form of `tool_use_result` (#63)

### Changed
- `DefaultMaxBufferSize` raised from 1MB to 32MB; single lines of 4-5MB (image and
  attachment tool results) are ordinary (#65)
- An unrecognised content block type is no longer a parse error; a block with no `type`
  field still is (#63)

## [0.10.0] - 2026-08-05

### Added
- `TaskUpdatedMessage` typed lifecycle message for `system`/`task_updated` events, with
  `TaskID`, `Patch`, `Status` (derived defensively from `patch.status`), `SessionID`, `UUID`,
  and an `IsTerminal()` helper (ported from Python SDK v0.2.101)
- `TaskUpdatedStatus*` constants (`pending`, `running`, `paused`, `completed`, `failed`, `killed`)
- `IsTerminalTaskStatus()` helper spanning both task lifecycle vocabularies
  (`stopped` from `task_notification`, raw `killed` from `task_updated`), so consumers
  tracking active background tasks no longer hang when a task finishes via a
  `task_updated` patch without a corresponding `task_notification`

### Fixed
- `UnmarshalMessage` now routes `system` messages with task lifecycle subtypes
  (`task_started`, `task_progress`, `task_notification`, `task_updated`) to their typed
  messages — previously these only matched top-level types the CLI never emits, so they
  surfaced as generic `SystemMessage`s (#60)
- Pass `--include-partial-messages` flag to the CLI so `WithIncludePartialMessages(true)`
  actually enables `StreamEvent`/`thinking_delta` streaming (#59, thanks @LuoYY)

### Changed
- Removed unused `golang.org/x/net` dependency — the SDK is stdlib-only again (#58)
- Restored `go 1.24` directive in go.mod to keep Go 1.24 consumer support (#61)

## [0.9.0] - 2026-05-14

### Added — Python SDK Parity

#### SessionStore & Session Management
- `SessionStore` interface and `InMemorySessionStore` for transcript persistence
- Session management functions: `ListSessions`, `GetSessionInfo`, `GetSessionMessages`,
  `ListSubagents`, `GetSubagentMessages`, `RenameSession`, `TagSession`, `DeleteSession`, `ForkSession`
- `ProjectKeyForDirectory` helper for deriving project keys from paths
- `SessionStoreFlushMode` (batched/eager) for controlling write timing
- `WithSessionStore()` and `WithSessionStoreFlush()` builder methods

#### New Message & Content Block Types
- `TaskStartedMessage`, `TaskProgressMessage`, `TaskNotificationMessage` for task lifecycle
- `HookEventMessage` for hook lifecycle debugging
- `MirrorErrorMessage` for session store error reporting
- `ServerToolUseBlock` and `ServerToolResultBlock` content blocks
- `TaskUsage`, `TaskBudget` structs for token-aware execution

#### MCP Typed Status Structs
- `McpServerConnectionStatus` type with constants (connected, disconnected, connecting, error)
- `McpServerInfo`, `McpToolInfo`, `McpStatusResponse` typed structs
- `ToolAnnotations` (ReadOnly, Destructive, OpenWorld, MaxResultSizeChars) on `Tool`
- Annotations included in `handleListTools` tool listing

#### Public Interfaces & Constants
- Public `Transport` interface in `types` package for custom transports and test mocking
- Public `Version` constant (`"0.9.0"`) and `MinimumCLIVersion` in root package
- `ClaudeSDKError` base error type with `Is()`, `Unwrap()`, and `IsClaudeSDKError()` helper

#### Forward Compatibility
- `UnmarshalMessage` now falls back to `SystemMessage` for unknown message types
  instead of returning an error, matching Python SDK behavior

#### Expanded Options
- `ThinkingDisplay` type (`"summarized"`, `"omitted"`) and `Display` field on `ThinkingConfig`
- `SandboxNetworkConfig` (AllowedDomains, DeniedDomains, AllowUnixSockets, proxy ports, etc.)
- `SandboxIgnoreViolations` (Files, Network)
- Expanded `SandboxSettings` with Enabled, AutoAllowBashIfSandboxed, ExcludedCommands, Network, IgnoreViolations
- `SystemPromptPreset.ExcludeDynamicSections` for cross-user prompt caching
- `EffortXHigh` effort level
- `PermissionModeAuto` permission mode
- `TaskBudget`, `Skills`, `IncludeHookEvents`, `StrictMcpConfig` fields on `ClaudeAgentOptions`
- `AgentDefinition` fields: `InitialPrompt`, `Background`, `Effort`, `PermissionMode`
- Builder methods: `WithTaskBudget`, `WithSkills`, `WithIncludeHookEvents`, `WithStrictMcpConfig`, `WithThinkingDisplay`
- CLI flag support: `--include-hook-events`, `--strict-mcp-config`, `--skills`
- Agent definition fields wired through control protocol `initialize`

### Fixed
- gofmt comment formatting in `middleware/rtk/stats.go`
- gosec G204 warning in `middleware/rtk/stats.go` (added `#nosec` annotation)
- Updated `TestParseMessage_InvalidJSON` for forward-compatible message parsing

## [0.8.2] - 2026-04-19

### Fixed
- `middleware/rtk.TrackingDBPath()` returned the wrong filename
  (`tracking.db`) — rtk 0.37.1 actually stores its SQLite database as
  `history.db` (verified against a running sandbox at
  `~/.local/share/rtk/history.db`). All platform branches now return
  `history.db`, so callers doing `os.Stat(TrackingDBPath())` get a
  true positive when rtk has recorded any commands.
- Updated the 3 platform-path tests to assert the corrected filename.

## [0.8.1] - 2026-04-19

### Added
- `middleware/rtk` stats helpers for surfacing RTK compression savings
  in UIs and dashboards:
  - `Gain(ctx, opts...)` shells out to `rtk gain --format json` and
    decodes into typed Go structs (`GainExport`, `GainSummary`,
    `DayStats`, `WeekStats`, `MonthStats`). Options:
    `WithProject`, `WithDaily`, `WithWeekly`, `WithMonthly`, `WithAll`,
    `WithGainBinary`, `WithGainEnv`.
  - `TrackingDBPath()` returns the platform-specific path to rtk's
    SQLite tracking database (macOS `~/Library/Application Support/rtk`,
    Linux `$XDG_DATA_HOME/rtk` with `~/.local/share/rtk` fallback,
    Windows `%APPDATA%/rtk`). Callers who want per-invocation rows
    (which `rtk gain` does not export as JSON) can open the DB directly.
  - `IsInstalled(binary)` thin `exec.LookPath` wrapper for cheap
    health-check style calls.
  - `ErrRTKNotInstalled` sentinel and `*GainError` with preserved
    stderr for actionable error handling.
- 12 additional tests covering Gain argv construction, all breakdown
  flags, non-zero exits, empty/invalid JSON, missing binary, custom
  binary names, and platform-specific tracking DB paths.

### Notes
- `rtk gain --history`, `--failures`, and `--quota` remain text-only
  upstream; these have no JSON export path and are not wrapped.

## [0.8.0] - 2026-04-19

### Added
- `middleware/rtk` package: optional `PreToolUse` hook that wraps Bash
  commands with the [RTK](https://github.com/rtk-ai/rtk) CLI proxy to
  compress command output by 60-90% before it reaches the model.
  - Options: `WithBinary`, `WithCommands` (zero-args is a safe no-op,
    not a wipe), `WithAddedCommands`, `WithBlocked`, `WithUltraCompact`,
    `OnlyIfInstalled` (graceful degradation when rtk isn't on PATH).
  - Shell-aware rewriter tracks quotes, escapes, backticks, and
    parenthesis depth (incl. `$(...)` command substitution and
    subshells), so operators inside nested contexts do not split.
  - Wrapper-flag-value heuristic handles `sudo -u deploy git …`,
    `nice -n 10 git …`, `env -i PATH=/bin git …` correctly while
    refusing to swallow arguments of bare commands like `echo git`.
  - 27 unit tests incl. lossless segment round-trip fidelity.
- `examples/with_rtk/main.go` demonstrating RTK middleware usage.
- New **Middleware** section in README documenting the extensibility
  pattern and the `middleware/rtk` subpackage.

## [0.7.0] - 2026-04-01

### Added
- 9 new Client control methods: `SetModel`, `Interrupt`, `SetPermissionMode`, `StopTask`, `RewindFiles`, `ReconnectMcpServer`, `ToggleMcpServer`, `GetMcpStatus`, `GetServerInfo`
- `RateLimitEvent` and `RateLimitInfo` message types for rate limit monitoring
- `AssistantMessageError` struct for error details on assistant messages
- Missing fields on `AssistantMessage`: `Error`, `Usage`, `MessageID`, `StopReason`, `SessionID`, `UUID`
- Missing fields on `ResultMessage`: `StopReason`, `StructuredOutput`, `ModelUsage`, `PermissionDenials`, `UUID`
- Missing fields on `UserMessage`: `UUID`, `ToolUseResult`
- `PermissionModeDontAsk` constant
- CLI arg serialization for `AllowedTools`, `DisallowedTools`, `MaxTurns`, `AddDirs`, `Settings`, `McpServers`, `ContinueConversation`

### Fixed
- **Agents delivery**: Removed `--agents` CLI flag, agents now sent via `initialize` control protocol (matching Python/TypeScript SDK)
- **Output format**: Changed `--output-format` to `--json-schema` to match Python SDK
- **Thinking config**: Changed from full JSON `--thinking` to extracting budget as `--max-thinking-tokens` to match Python SDK
- **File checkpointing**: Changed from CLI flag to `CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING` env var to match Python SDK
- **Environment**: Filter `CLAUDECODE` env vars to prevent subprocess nesting bugs
- **Entrypoint**: Changed from `"agent"` to `"sdk-go"` for proper SDK identification

## [0.6.1] - 2026-03-31

### Fixed
- CLI arg serialization for v0.6.0 options fields — `ThinkingConfig`, `Effort`, `FallbackModel`, `OutputFormat`, `Sandbox`, `EnableFileCheckpointing`, and `SystemPromptFile` now actually get passed to the Claude CLI subprocess (were previously dead code)
- Updated `VERSION` file from `0.5.1` to `0.6.0`
- Updated `SDKVersion` constant from `0.1.0` to `0.6.0`

### Added
- Comprehensive tests for all new CLI argument serialization paths
- `--system-prompt-file` support in `buildCommandArgs()` for file-based system prompts

## [0.6.0] - 2026-03-31

### Added
- Skills support for agent definitions (`Skills []string` field)
- Memory field for agent definitions (`Memory *string`)
- MCP servers field for agent definitions (`McpServers []interface{}`)
- Four new hook event types: `PostToolUseFailure`, `SubagentStart`, `Notification`, `PermissionRequest`
- Subagent context fields (`agent_id`, `agent_type`) on hook inputs
- `tool_use_id` field on `PreToolUseHookInput` and `PostToolUseHookInput`
- `agent_transcript_path` field on `SubagentStopHookInput`
- `HookMatcher.Timeout` field with control protocol serialization
- `ThinkingConfig` type with `NewThinkingAdaptive()`, `NewThinkingEnabled()`, `NewThinkingDisabled()` constructors
- `EffortLevel` type (low/medium/high/max)
- `SandboxSettings` struct for Bash sandbox configuration
- `SystemPromptFile` struct for file-based system prompts
- New `ClaudeAgentOptions` fields: `FallbackModel`, `Thinking`, `Effort`, `Sandbox`, `OutputFormat`, `EnableFileCheckpointing`
- Builder methods: `WithFallbackModel`, `WithThinking`, `WithEffort`, `WithSandbox`, `WithOutputFormat`, `WithEnableFileCheckpointing`, `WithSystemPromptFile`

### Fixed
- Flaky `TestSDKMCPServer_HandleListTools` test caused by non-deterministic map iteration order on Go 1.25

## [0.2.9] - 2025-12-07

### Added
- Beta API feature support via `WithBetas()` and `WithBeta()` builder methods
- Support for Anthropic beta APIs like extended context windows (`context-1m-2025-08-07`)
- Pass beta feature flags to Claude Code CLI via `--betas` flag
- Comprehensive example demonstrating beta feature usage (`examples/with_betas/`)
- Extensive unit tests for betas functionality in both options and transport layers

### Details
- Implements feature parity with Python SDK v0.1.12+ for beta support
- Full CLI flag generation testing for `--betas` argument passing
- Supports multiple simultaneous beta features
- Method chaining support for fluent API usage
- Closes #23

## [0.2.2] - 2025-10-19

### Added
- Permission mode support with proper CLI flag passing
- Verbose logging option that can be enabled via `ClaudeAgentOptions.Verbose`
- System prompt support via `--system-prompt` flag to Claude CLI
- Permission prompt tool flag (`--permission-prompt-tool stdio`) for control protocol

### Fixed
- Control request handling for CLI-initiated requests without `request_id`
  - SDK now automatically generates request IDs for CLI-initiated control requests
  - Fixes permission callbacks that were failing silently
- Request ID parsing from top-level field in control_request messages
  - CLI sends `request_id` at top level, not inside request object
  - Fixes issue where control responses weren't matched to requests
  - Permission approvals are now properly recognized by CLI
- Client now properly passes options to transport layer
- Control protocol initialization and bidirectional communication

### Changed
- Enhanced control request logging for better debugging
- Updated `SubprocessCLITransport` to accept and use `ClaudeAgentOptions`
- Improved `SystemMessage` type with `RequestID` field for control protocol

## [0.1.0] - 2025-10-18

### Initial Release - Complete Port from Python SDK

This is the first stable release of the Claude Agent SDK for Go, porting all core functionality from the official Python SDK v0.1.3.

#### Phase 1: Foundation & Types
- ✅ Error types with proper wrapping (CLINotFound, CLIConnection, ProcessError, etc.)
- ✅ Message types (UserMessage, AssistantMessage, SystemMessage, ResultMessage, StreamEvent)
- ✅ Content block types (TextBlock, ThinkingBlock, ToolUseBlock, ToolResultBlock)
- ✅ Control protocol types (PermissionMode, HookEvent, ControlRequest/Response)
- ✅ Options builder pattern (ClaudeAgentOptions with fluent API)
- ✅ ~1,242 lines of well-tested type definitions

#### Phase 2: Transport Layer
- ✅ Abstract Transport interface for pluggable implementations
- ✅ SubprocessCLITransport implementation for Claude Code CLI
- ✅ CLI discovery and path resolution (PATH, homebrew, npm locations)
- ✅ Bidirectional JSON lines protocol communication
- ✅ Stream buffering and async message reading
- ✅ Proper resource cleanup and goroutine management
- ✅ ~1,096 lines of transport infrastructure

#### Phase 3: Message Parsing
- ✅ JSON unmarshaling for all message types
- ✅ Content block parsing with discriminator types
- ✅ Union type handling for flexible message content
- ✅ Custom JSON unmarshaling for complex types
- ✅ 60+ unit tests for parsing scenarios
- ✅ ~1,488 lines of parsing logic

#### Phase 4: Control Protocol
- ✅ Bidirectional control protocol implementation
- ✅ Tool permission callbacks with structured responses
- ✅ Hook system for lifecycle events (PreToolUse, PostToolUse, etc.)
- ✅ MCP (Model Context Protocol) server support
- ✅ Request/response marshaling and routing
- ✅ ~1,654 lines of control protocol handling

#### Phase 5: Public API
- ✅ Query function for one-shot queries with streaming responses
- ✅ Client type for interactive multi-turn sessions
- ✅ Proper context handling and cancellation support
- ✅ Channel-based streaming for idiomatic Go concurrency
- ✅ Error handling with typed error detection
- ✅ ~1,222 lines of public API

#### Phase 6: Testing & Validation
- ✅ 9 integration tests covering full workflows
- ✅ 15 performance benchmarks for critical paths
- ✅ 14 test helper functions for mock CLI and assertions
- ✅ Goroutine leak detection in all tests
- ✅ Coverage reporting and validation
- ✅ GitHub Actions CI/CD (Go 1.20, 1.21, 1.22)
- ✅ 60%+ code coverage across packages
- ✅ ~2,079 lines of test code

#### Phase 7: Documentation & Examples
- ✅ 4 complete, runnable example applications
  - Simple one-shot query example
  - Interactive multi-turn conversation
  - Tool permission callbacks for safety
  - Lifecycle hook events integration
- ✅ Updated README with feature descriptions
- ✅ API reference documentation
- ✅ Architecture overview
- ✅ Installation and quick start guides
- ✅ ~357 lines of example code

#### Phase 8: Polish & Release
- ✅ Version file (0.1.0)
- ✅ Comprehensive CHANGELOG
- ✅ Final code validation and cleanup
- ✅ Production-ready status confirmed

### Features

#### Core Functionality
- 🚀 One-shot queries with the simple `Query()` function
- 🔄 Interactive client sessions with `Client` type
- 🛠️ Tool integration with permission callbacks
- 🎣 Hook system for lifecycle event handling
- 📡 MCP server support for custom tools
- ⚡ Full message streaming with channels
- 🎯 Idiomatic Go with goroutines and context

#### Quality
- 📦 Zero external dependencies (stdlib only)
- 🧪 Comprehensive test suite with mock CLI
- 📊 60%+ code coverage across packages
- ✅ All linters passing (go fmt, go vet, golangci-lint)
- 🔄 GitHub Actions CI/CD with Go 1.20, 1.21, 1.22
- 📝 Extensive documentation and examples

#### Code Quality Metrics
- **Production Code**: ~9,800 lines
- **Test Code**: ~2,100 lines
- **Examples**: 4 applications (357 lines)
- **Total**: ~12,260 lines
- **Coverage**: 60%+ average
- **Goroutine Leaks**: 0 detected
- **All Linters**: Passing

### Supported Go Versions
- Go 1.24+

### Known Limitations
- Windows support is minimal (subprocess CLI discovery)
- No automatic CLI version updates
- gRPC transport alternative not yet implemented

### Dependencies
- **Runtime**: Go stdlib only
- **Development**: golangci-lint, go test

### Breaking Changes
None - this is the first release.

### Bug Fixes
- Fixed CLI invocation command flags to use correct protocol format (#9)
  - Changed from `agent --stdio` to `--print --input-format=stream-json --output-format=stream-json --verbose`
  - Updated query message structure to match Python SDK format with nested message object
  - Added `parent_tool_use_id` and `session_id` fields to protocol messages
- Added support for nested message format in AssistantMessage parsing
  - Handle nested `message.content` format from Claude CLI responses
  - Extract model field from nested message structure
  - Fall back to top-level content for backward compatibility
- Fixed interactive client connection hang and added verbose logging (#10)
  - Made verbose logging configurable via `CLAUDE_AGENT_VERBOSE` environment variable
  - Fixed Client.Connect() to wait for control protocol initialization
  - Added stderr logging to file at `~/.claude/agents_server/cli_stderr.log`
  - Improved error handling in control protocol initialization

### Security
- All tool usage controlled via permission callbacks
- No credentials embedded in code
- Proper resource cleanup to prevent leaks
- Context-aware cancellation support

### Contributors
- Rasmus Schlunsen (https://github.com/schlunsen)

### Acknowledgments
- Official [Claude Agent SDK for Python](https://github.com/anthropics/claude-agent-sdk-python)
- Anthropic for the Claude API and Claude Code CLI
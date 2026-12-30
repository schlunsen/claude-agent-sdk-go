package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/schlunsen/claude-agent-sdk-go/internal/log"
	"github.com/schlunsen/claude-agent-sdk-go/types"
)

const (
	// SDKVersion is the version identifier for this SDK
	SDKVersion = "0.13.0"

	// SDKReadsSessionStateEnv asks the CLI for session_state_changed frames
	// marked sdk_host_only, which Query reads to tell when a run is over.
	SDKReadsSessionStateEnv = "CLAUDE_CODE_SDK_READS_SESSION_STATE"
)

// SubprocessCLITransport implements Transport using a Claude Code CLI subprocess.
// It manages the subprocess lifecycle, stdin/stdout/stderr pipes, and message streaming.
type SubprocessCLITransport struct {
	cliPath         string
	cwd             string
	env             map[string]string
	logger          *log.Logger
	resumeSessionID string                    // Optional session ID to resume conversation
	options         *types.ClaudeAgentOptions // Options for CLI configuration

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	ctx    context.Context
	cancel context.CancelFunc

	// Message streaming
	messages chan types.Message

	// Writer for stdin
	writer *JSONLineWriter
	// inputEnded is set once EndInput closed stdin
	inputEnded bool
	// argsErr is the first option buildCommandArgs could not turn into a flag.
	// Connect returns it instead of starting a CLI that lacks the option.
	argsErr error

	// Error tracking
	mu    sync.Mutex
	err   error
	ready bool

	// Process exit. waitOnce guards cmd.Wait, which may be called only once;
	// exited is closed after it returns and waitErr is set.
	waitOnce sync.Once
	exited   chan struct{}
	waitErr  error
	// exitErr is why the message stream ended, if the CLI failed on its own.
	exitErr error
	// stderrDone is closed once stderr has been read to its end.
	stderrDone chan struct{}
	stderrTail []string
}

const (
	// stderrTailLines is how much stderr a ProcessError quotes.
	stderrTailLines = 10
	// stderrGrace is how long to wait for the rest of stderr after stdout
	// ended. A process the CLI left behind can hold stderr open.
	stderrGrace = time.Second
)

// NewSubprocessCLITransport creates a new transport instance.
// The cliPath should point to the claude binary.
// The cwd is the working directory for the subprocess (empty string uses current directory).
// The env map contains additional environment variables to set for the subprocess.
// The logger is used for debug/diagnostic output.
// The resumeSessionID is an optional session ID to resume a previous conversation.
// The options contains configuration for the CLI.
func NewSubprocessCLITransport(cliPath, cwd string, env map[string]string, logger *log.Logger, resumeSessionID string, options *types.ClaudeAgentOptions) *SubprocessCLITransport {
	return &SubprocessCLITransport{
		cliPath:         cliPath,
		cwd:             cwd,
		env:             env,
		logger:          logger,
		resumeSessionID: resumeSessionID,
		options:         options,
		messages:        make(chan types.Message, 10), // Buffered channel for smooth streaming
	}
}

// Connect starts the Claude Code CLI subprocess and establishes communication pipes.
// It launches the subprocess with "agent --stdio" arguments and sets up the environment.
func (t *SubprocessCLITransport) Connect(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.cmd != nil {
		return nil // Already connected
	}

	t.logger.Debug("Starting Claude CLI subprocess: %s", t.cliPath)

	// Build command arguments
	args := t.buildCommandArgs()
	if t.argsErr != nil {
		return t.argsErr
	}

	// Create cancellable context
	t.ctx, t.cancel = context.WithCancel(ctx)

	// Log the full command for debugging
	t.logger.Debug("Claude CLI command: %s %v", t.cliPath, redactArgs(args))

	// Create command with arguments
	t.cmd = exec.CommandContext(t.ctx, t.cliPath, args...) // #nosec G204 -- cliPath is validated via findCLI()

	// Set working directory if provided
	if t.cwd != "" {
		t.cmd.Dir = t.cwd
	}

	// Set up environment variables
	// Start with current environment, filtering out CLAUDECODE vars to prevent nesting
	for _, envVar := range os.Environ() {
		if !strings.HasPrefix(envVar, "CLAUDECODE") {
			t.cmd.Env = append(t.cmd.Env, envVar)
		}
	}

	// Add SDK-specific variables
	t.cmd.Env = append(t.cmd.Env, "CLAUDE_CODE_ENTRYPOINT=sdk-go")
	t.cmd.Env = append(t.cmd.Env, fmt.Sprintf("CLAUDE_AGENT_SDK_VERSION=%s", SDKVersion))

	// Add model environment variable if specified in options (ANTHROPIC_MODEL)
	// This is critical - both CLI flag and env var should be set for maximum compatibility
	if t.options != nil && t.options.Model != nil {
		t.cmd.Env = append(t.cmd.Env, fmt.Sprintf("ANTHROPIC_MODEL=%s", *t.options.Model))
		t.logger.Debug("Setting ANTHROPIC_MODEL environment variable: %s", *t.options.Model)
	} else {
		t.logger.Debug("ANTHROPIC_MODEL not set (using CLI default)")
	}

	// Add base URL environment variable if specified in options (ANTHROPIC_BASE_URL)
	// If not set, Claude CLI will use default Anthropic API endpoint
	if t.options != nil && t.options.BaseURL != nil {
		t.cmd.Env = append(t.cmd.Env, fmt.Sprintf("ANTHROPIC_BASE_URL=%s", *t.options.BaseURL))
		t.logger.Debug("Setting ANTHROPIC_BASE_URL environment variable: %s", *t.options.BaseURL)
	} else {
		t.logger.Debug("ANTHROPIC_BASE_URL not set (using default Anthropic API)")
	}

	// Add file checkpointing environment variable if enabled
	if t.options != nil && t.options.EnableFileCheckpointing {
		t.cmd.Env = append(t.cmd.Env, "CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING=true")
		t.logger.Debug("Enabling file checkpointing via environment variable")
	}

	// Add custom environment variables (these can override the above if needed)
	for key, value := range t.env {
		t.cmd.Env = append(t.cmd.Env, fmt.Sprintf("%s=%s", key, value))
		t.logger.Debug("Setting custom environment variable: %s=%s", key, value)
	}

	// Ask the CLI for the session_state_changed frames marked sdk_host_only.
	// Query reads them to tell when a run is over before closing stdin, and
	// keeps them out of the caller's stream. A caller who sets the variable
	// chooses for themselves; CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS stays the
	// caller's own opt-in to seeing the frames. CLIs that predate it send none.
	if !t.envHas(SDKReadsSessionStateEnv) {
		t.cmd.Env = append(t.cmd.Env, SDKReadsSessionStateEnv+"=1")
	}

	// Set up pipes
	var err error

	t.stdin, err = t.cmd.StdinPipe()
	if err != nil {
		return types.NewCLIConnectionErrorWithCause("failed to create stdin pipe", err)
	}

	t.stdout, err = t.cmd.StdoutPipe()
	if err != nil {
		return types.NewCLIConnectionErrorWithCause("failed to create stdout pipe", err)
	}

	t.stderr, err = t.cmd.StderrPipe()
	if err != nil {
		return types.NewCLIConnectionErrorWithCause("failed to create stderr pipe", err)
	}

	// Start the process
	if err := t.cmd.Start(); err != nil {
		t.logger.Error("Failed to start subprocess: %v", err)
		return types.NewCLIConnectionErrorWithCause("failed to start subprocess", err)
	}
	t.logger.Debug("CLI subprocess started successfully (PID: %d)", t.cmd.Process.Pid)

	// Create JSON line writer for stdin
	t.writer = NewJSONLineWriter(t.stdin)

	t.exited = make(chan struct{})
	t.stderrDone = make(chan struct{})

	// Launch message reader loop in goroutine
	go t.messageReaderLoop(t.ctx)

	// Launch stderr reader for debugging
	go t.readStderr(t.ctx)

	// Mark as ready
	t.ready = true
	t.logger.Debug("Transport ready for communication")

	return nil
}

// maxBufferSize returns the largest CLI output line the transport accepts:
// ClaudeAgentOptions.MaxBufferSize when set, DefaultMaxBufferSize otherwise.
// (The option existed before but nothing read it, so WithMaxBufferSize had no
// effect.)
func (t *SubprocessCLITransport) maxBufferSize() int {
	if t.options != nil && t.options.MaxBufferSize != nil && *t.options.MaxBufferSize > 0 {
		return *t.options.MaxBufferSize
	}
	return DefaultMaxBufferSize
}

// messageReaderLoop reads JSON lines from stdout and parses them into messages.
// It runs in a goroutine and sends messages to the messages channel.
// It respects context cancellation and closes the messages channel when done.
func (t *SubprocessCLITransport) messageReaderLoop(ctx context.Context) {
	defer close(t.messages)

	t.logger.Debug("Message reader loop started")
	reader := NewJSONLineReaderWithSize(t.stdout, t.maxBufferSize())

	for {
		// Check for context cancellation
		select {
		case <-ctx.Done():
			t.logger.Debug("Message reader loop stopped: context cancelled")
			return
		default:
		}

		// Read next JSON line
		line, err := reader.ReadLine()
		if err != nil {
			if err == io.EOF {
				t.logger.Debug("Message reader loop stopped: EOF from CLI")
				t.recordExit(ctx)
				return
			}

			var tooLong *LineTooLongError
			if errors.As(err, &tooLong) {
				// The oversized line has been consumed, so the stream is still
				// usable: lose this one message rather than the session. It is
				// logged but not stored as the transport error, which is
				// reserved for failures of the transport itself.
				t.logger.Warning("Dropped a %d-byte message from CLI stdout: it exceeds the %d-byte limit (raise it with WithMaxBufferSize)", tooLong.Size, tooLong.MaxSize)
				continue
			}

			if ctx.Err() != nil {
				return // Close shut the pipe
			}
			t.logger.Error("Failed to read from CLI stdout: %v", err)
			// Store error and return
			readErr := types.NewJSONDecodeErrorWithCause(
				"failed to read JSON line from subprocess",
				string(line),
				err,
			)
			t.OnError(readErr)
			t.mu.Lock()
			t.exitErr = readErr
			t.mu.Unlock()
			return
		}

		// Skip empty lines
		if len(line) == 0 {
			continue
		}

		// Parse JSON into message
		msg, err := types.UnmarshalMessage(line)
		if err != nil {
			t.logger.Warning("Failed to parse message from CLI: %v", err)
			// Store parse error but continue reading
			t.OnError(err)
			continue
		}

		t.logger.Debug("Received message from CLI: type=%s", msg.GetMessageType())

		// Send message to channel (respect context cancellation)
		select {
		case <-ctx.Done():
			return
		case t.messages <- msg:
			// Message sent successfully
		}
	}
}

// startWait reaps the process in the background, once. Wait closes the output
// pipes, so call it only when they have been read or are being abandoned.
func (t *SubprocessCLITransport) startWait() {
	t.waitOnce.Do(func() {
		go func() {
			t.waitErr = t.cmd.Wait()
			close(t.exited)
		}()
	})
}

// recordExit waits for the CLI to exit after its stdout ended and stores the
// error if it failed by itself. The message channel closes only afterwards, so
// whoever sees it close can read ExitError.
func (t *SubprocessCLITransport) recordExit(ctx context.Context) {
	if t.exited == nil {
		return // no process behind this stream
	}
	select {
	case <-t.stderrDone:
	case <-time.After(stderrGrace):
	case <-ctx.Done():
		return
	}
	t.startWait()
	select {
	case <-t.exited:
	case <-ctx.Done():
		return
	}
	if t.waitErr == nil || ctx.Err() != nil {
		return // a clean exit, or one Close or the caller caused
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if types.IsSessionNotFoundError(t.err) {
		t.exitErr = t.err
		return
	}
	failure := types.NewProcessErrorWithCause("the Claude Code CLI failed", t.waitErr)
	var exit *exec.ExitError
	if errors.As(t.waitErr, &exit) && exit.ExitCode() > 0 {
		failure = types.NewProcessErrorWithCode("the Claude Code CLI failed", exit.ExitCode())
	}
	if failure.Stderr = strings.Join(t.stderrTail, "\n"); failure.Stderr != "" {
		failure.Message += ": " + failure.Stderr
	}
	t.exitErr = failure
}

// ExitError returns why the CLI failed, once the message channel has closed.
// It is nil after a clean exit, or one that Close or the caller's context caused.
func (t *SubprocessCLITransport) ExitError() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.exitErr
}

// Write sends a JSON message to the subprocess stdin.
// The data should be a complete JSON string (newline will be added automatically).
func (t *SubprocessCLITransport) Write(ctx context.Context, data string) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.ready {
		return types.NewCLIConnectionError("transport is not ready for writing")
	}

	if t.inputEnded {
		return types.NewCLIConnectionError("cannot write to CLI: stdin was closed by EndInput")
	}

	if t.writer == nil {
		return types.NewCLIConnectionError("stdin writer not initialized")
	}

	t.logger.Debug("Sending message to CLI stdin")

	// Write JSON line (includes newline and flush)
	if err := t.writer.WriteLine(data); err != nil {
		t.ready = false
		t.err = types.NewCLIConnectionErrorWithCause("failed to write to subprocess stdin", err)
		t.logger.Error("Failed to write to CLI stdin: %v", err)
		return t.err
	}

	return nil
}

// EndInput closes stdin so the CLI sees the end of its input. The process keeps
// running: it finishes the turn and any background work, then exits on its
// own, which closes the message channel. Later writes fail. Calling it again,
// or after Close, does nothing.
func (t *SubprocessCLITransport) EndInput(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.stdin == nil {
		return nil
	}
	t.logger.Debug("Closing CLI stdin (end of input)")
	err := t.stdin.Close()
	t.stdin = nil
	t.writer = nil
	t.inputEnded = true
	if err != nil {
		return types.NewCLIConnectionErrorWithCause("failed to close subprocess stdin", err)
	}
	return nil
}

// envHas reports whether the CLI's environment gets key from either the
// inherited environment or the configured env. Keys compare case-insensitively,
// as Windows environments do.
func (t *SubprocessCLITransport) envHas(key string) bool {
	for _, envVar := range os.Environ() {
		if k, _, ok := strings.Cut(envVar, "="); ok && strings.EqualFold(k, key) {
			return true
		}
	}
	for k := range t.env {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// ReadMessages returns a channel of incoming messages from the subprocess.
// The channel is closed when the subprocess exits or an error occurs.
func (t *SubprocessCLITransport) ReadMessages(ctx context.Context) <-chan types.Message {
	return t.messages
}

// buildCommandArgs builds the command line arguments for the CLI subprocess.
// This is extracted into a separate method to allow for testing.
// An option that cannot be passed on is reported through t.argsErr.
func (t *SubprocessCLITransport) buildCommandArgs() []string {
	t.argsErr = nil
	args := []string{
		"--input-format=stream-json",
		"--output-format=stream-json",
		"--verbose",
	}

	// Add permission prompt tool if specified
	if t.options != nil && t.options.PermissionPromptToolName != nil {
		args = append(args, "--permission-prompt-tool", *t.options.PermissionPromptToolName)
		t.logger.Debug("Setting permission prompt tool: %s", *t.options.PermissionPromptToolName)
	}

	// Add permission mode if specified
	if t.options != nil && t.options.PermissionMode != nil {
		args = append(args, "--permission-mode", string(*t.options.PermissionMode))
		t.logger.Debug("Setting permission mode: %s", string(*t.options.PermissionMode))
	}

	// Add system prompt - always pass the flag to match Python SDK behavior
	// When nil, pass empty string to prevent unintended Claude Code defaults
	if t.options != nil {
		switch prompt := NormalizeSystemPrompt(t.options.SystemPrompt).(type) {
		case nil:
			// Default to empty system prompt when not specified
			args = append(args, "--system-prompt", "")
			t.logger.Debug("Setting empty system prompt (default)")
		case string:
			args = append(args, "--system-prompt", prompt)
			t.logger.Debug("Setting system prompt: %s", prompt)
		case types.SystemPromptPreset:
			args = append(args, t.presetPromptArgs(&prompt)...)
		case *types.SystemPromptPreset:
			args = append(args, t.presetPromptArgs(prompt)...)
		case types.SystemPromptFile:
			args = append(args, "--system-prompt-file", prompt.Path)
			t.logger.Debug("Setting system prompt from file: %s", prompt.Path)
		case *types.SystemPromptFile:
			if prompt == nil {
				args = append(args, "--system-prompt", "")
			} else {
				args = append(args, "--system-prompt-file", prompt.Path)
				t.logger.Debug("Setting system prompt from file: %s", prompt.Path)
			}
		default:
			t.failArgs(types.NewCLIConnectionError(fmt.Sprintf("unsupported SystemPrompt type %T", prompt)))
		}
	} else {
		// No options provided, use empty system prompt
		args = append(args, "--system-prompt", "")
		t.logger.Debug("Setting empty system prompt (no options)")
	}

	// Add model if specified
	if t.options != nil && t.options.Model != nil {
		args = append(args, "--model", *t.options.Model)
		t.logger.Debug("Setting model: %s", *t.options.Model)
	}

	// Add --resume flag if resuming a conversation
	if t.resumeSessionID != "" {
		// Attached, so an ID from untrusted input cannot be read as an option
		args = append(args, "--resume="+t.resumeSessionID)
		t.logger.Debug("Resuming Claude CLI conversation with session ID: %s", t.resumeSessionID)
	}

	// Add --fork-session flag if forking a resumed session
	if t.options != nil && t.options.ForkSession {
		args = append(args, "--fork-session")
		t.logger.Debug("Forking resumed session to new session ID")
	}

	// Add permission bypass flags if enabled
	if t.options != nil {
		// Must set allow flag first (acts as safety switch)
		if t.options.AllowDangerouslySkipPermissions {
			args = append(args, "--allow-dangerously-skip-permissions")
			t.logger.Debug("Allowing permission bypass (safety switch enabled)")

			// Only add skip flag if allow flag is also set
			if t.options.DangerouslySkipPermissions {
				args = append(args, "--dangerously-skip-permissions")
				t.logger.Debug("DANGER: Bypassing all permissions - use only in sandboxed environments!")
			}
		}
	}

	// Add extended thinking configuration
	if t.options != nil && t.options.Thinking != nil {
		thinking := t.options.Thinking
		if thinking.Type == "enabled" && thinking.BudgetTokens != nil {
			args = append(args, "--max-thinking-tokens", strconv.Itoa(*thinking.BudgetTokens))
			t.logger.Debug("Setting max thinking tokens: %d", *thinking.BudgetTokens)
		} else {
			args = append(args, "--thinking", thinking.Type)
			t.logger.Debug("Setting thinking mode: %s", thinking.Type)
		}
		if thinking.Type != "disabled" && thinking.Display != nil {
			args = append(args, "--thinking-display", string(*thinking.Display))
			t.logger.Debug("Setting thinking display: %s", *thinking.Display)
		}
	} else if t.options != nil && t.options.MaxThinkingTokens != nil {
		// Deprecated fallback: use MaxThinkingTokens if Thinking is not set
		args = append(args, "--max-thinking-tokens", fmt.Sprintf("%d", *t.options.MaxThinkingTokens))
		t.logger.Debug("Setting max thinking tokens (deprecated): %d", *t.options.MaxThinkingTokens)
	}

	// Add effort level if specified
	if t.options != nil && t.options.Effort != nil {
		args = append(args, "--effort", string(*t.options.Effort))
		t.logger.Debug("Setting effort level: %s", string(*t.options.Effort))
	}

	// Add fallback model if specified
	if t.options != nil && t.options.FallbackModel != nil {
		args = append(args, "--fallback-model", *t.options.FallbackModel)
		t.logger.Debug("Setting fallback model: %s", *t.options.FallbackModel)
	}

	// Add output format if specified (JSON schema for structured output)
	if t.options != nil && t.options.OutputFormat != nil {
		schema, err := outputSchema(t.options.OutputFormat)
		if err != nil {
			t.failArgs(err)
		} else {
			args = append(args, "--json-schema", schema)
			t.logger.Debug("Setting JSON schema: %s", schema)
		}
	}

	// Note: File checkpointing is handled via environment variable in Connect()

	// Add budget limit if specified
	if t.options != nil && t.options.MaxBudgetUSD != nil {
		budget := strconv.FormatFloat(*t.options.MaxBudgetUSD, 'f', -1, 64)
		args = append(args, "--max-budget-usd", budget)
		t.logger.Debug("Setting max budget: $%s USD", budget)
	}

	// Add the API-side task budget, in tokens
	if t.options != nil && t.options.TaskBudget != nil {
		budget := t.options.TaskBudget
		//nolint:staticcheck // reads the deprecated field to report it
		if budget.MaxCostUSD != 0 {
			t.logger.Warning("Ignoring TaskBudget.MaxCostUSD: task budgets are in tokens only; use MaxBudgetUSD for a cost limit")
		}
		if budget.MaxTokens != 0 {
			args = append(args, "--task-budget", strconv.Itoa(budget.MaxTokens))
			t.logger.Debug("Setting task budget: %d tokens", budget.MaxTokens)
		}
	}

	// Add beta feature flags if specified
	if t.options != nil && len(t.options.Betas) > 0 {
		// One flag per beta: the CLI does not split a value on commas, and
		// ignores a combined one as an unknown beta.
		for _, beta := range t.options.Betas {
			args = append(args, "--betas", beta)
			t.logger.Debug("Adding beta feature flag: %s", beta)
		}
	}

	// Add plugin directories
	if t.options != nil && len(t.options.Plugins) > 0 {
		for _, plugin := range t.options.Plugins {
			if plugin.Type == "local" {
				args = append(args, "--plugin-dir", plugin.Path)
				t.logger.Debug("Adding plugin directory: %s", plugin.Path)
			} else {
				// This shouldn't happen if NewPluginConfig is used, but handle it anyway
				t.logger.Warning("Skipping unsupported plugin type: %s", plugin.Type)
			}
		}
	}

	// The Skills option adds to the allowed tools and defaults the setting sources
	var allowedTools []string
	var settingSources []types.SettingSource
	if t.options != nil {
		var err error
		if allowedTools, settingSources, err = t.applySkillsDefaults(); err != nil {
			t.failArgs(err)
		}
	}

	// Add allowed tools if specified (comma-separated)
	if len(allowedTools) > 0 {
		args = append(args, "--allowedTools", joinStrings(allowedTools, ","))
		t.logger.Debug("Setting allowed tools: %s", joinStrings(allowedTools, ","))
	}

	// Add disallowed tools if specified (comma-separated)
	if t.options != nil && len(t.options.DisallowedTools) > 0 {
		args = append(args, "--disallowedTools", joinStrings(t.options.DisallowedTools, ","))
		t.logger.Debug("Setting disallowed tools: %s", joinStrings(t.options.DisallowedTools, ","))
	}

	// Add max turns if specified
	if t.options != nil && t.options.MaxTurns != nil {
		args = append(args, "--max-turns", fmt.Sprintf("%d", *t.options.MaxTurns))
		t.logger.Debug("Setting max turns: %d", *t.options.MaxTurns)
	}

	// Add additional directories (one flag per dir)
	if t.options != nil && len(t.options.AddDirs) > 0 {
		for _, dir := range t.options.AddDirs {
			args = append(args, "--add-dir", dir)
			t.logger.Debug("Adding directory: %s", dir)
		}
	}

	// Add settings, which also carry the sandbox configuration
	if t.options != nil {
		settings, err := t.buildSettingsValue()
		if err != nil {
			t.failArgs(err)
		} else if settings != "" {
			if strings.HasPrefix(settings, "-") {
				// Only a file path can begin with "-"; "./" keeps the CLI
				// from reading it as an option.
				settings = "./" + settings
			}
			// The value is not logged: inline settings can hold secrets.
			args = append(args, "--settings", settings)
			t.logger.Debug("Setting settings (sandbox included: %t)", t.options.Sandbox != nil)
		}
	}

	// Add MCP servers configuration
	if t.options != nil {
		mcpArgs, err := mcpConfigArgs(t.options.McpServers)
		if err != nil {
			t.failArgs(types.NewCLIConnectionErrorWithCause("failed to encode McpServers", err))
		} else if len(mcpArgs) > 0 {
			args = append(args, mcpArgs...)
			t.logger.Debug("Setting MCP config")
		}
	}

	// Add continue conversation flag
	if t.options != nil && t.options.ContinueConversation {
		args = append(args, "--continue")
		t.logger.Debug("Continuing conversation")
	}

	// Add setting sources if specified (enables local slash commands, CLAUDE.md, etc.)
	// nil leaves the CLI default; an empty list loads no filesystem settings.
	if settingSources != nil {
		sources := make([]string, len(settingSources))
		for i, src := range settingSources {
			sources[i] = string(src)
		}
		args = append(args, "--setting-sources", joinStrings(sources, ","))
		t.logger.Debug("Setting sources: %s", joinStrings(sources, ","))
	}

	// Add include partial messages flag if enabled (enables thinking_delta stream events)
	if t.options != nil && t.options.IncludePartialMessages {
		args = append(args, "--include-partial-messages")
		t.logger.Debug("Including partial messages in stream (enables thinking_delta)")
	}

	// Add include hook events flag if enabled
	if t.options != nil && t.options.IncludeHookEvents {
		args = append(args, "--include-hook-events")
		t.logger.Debug("Including hook events in message stream")
	}

	// Add strict MCP config flag
	if t.options != nil && t.options.StrictMcpConfig {
		args = append(args, "--strict-mcp-config")
		t.logger.Debug("Using strict MCP config (ignoring CLI defaults)")
	}

	// Note: Agents are sent via the initialize control protocol, not CLI flags

	if t.options != nil && t.options.SubagentExecution != nil { //nolint:staticcheck // reports the deprecated option
		t.logger.Warning("Ignoring SubagentExecution: Claude Code has no such setting")
	}

	// Add extra args for flags the SDK has no option for
	if t.options != nil {
		flags := make([]string, 0, len(t.options.ExtraArgs))
		for flag := range t.options.ExtraArgs {
			if flag == settingsExtraArg && t.options.Sandbox != nil {
				continue // buildSettingsValue handled it
			}
			flags = append(flags, flag)
		}
		sort.Strings(flags)
		for _, flag := range flags {
			value := t.options.ExtraArgs[flag]
			switch {
			case value == nil:
				args = append(args, "--"+flag)
			case strings.HasPrefix(*value, "-"):
				// Attached, so the CLI cannot read the value as an option
				args = append(args, "--"+flag+"="+*value)
			default:
				args = append(args, "--"+flag, *value)
			}
			t.logger.Debug("Adding extra argument: --%s", flag)
		}
	}

	return args
}

// failArgs records the first option that could not be turned into a flag.
func (t *SubprocessCLITransport) failArgs(err error) {
	if t.argsErr == nil {
		t.argsErr = err
	}
}

// presetPromptArgs returns the flags for a preset system prompt. The CLI uses
// its own prompt when no system prompt flag is given, so only Append needs one.
func (t *SubprocessCLITransport) presetPromptArgs(preset *types.SystemPromptPreset) []string {
	if preset == nil {
		return []string{"--system-prompt", ""}
	}
	if preset.Append == nil {
		return nil
	}
	t.logger.Debug("Appending to system prompt preset: %s", *preset.Append)
	return []string{"--append-system-prompt", *preset.Append}
}

// outputSchema returns the JSON schema of an OutputFormat, which is either
// {"type": "json_schema", "schema": {...}} or the schema itself.
func outputSchema(format map[string]interface{}) (string, error) {
	var schema interface{} = format
	if format["type"] == "json_schema" {
		schema = format["schema"]
		if schema == nil {
			return "", types.NewCLIConnectionError(`OutputFormat has type "json_schema" but no "schema"`)
		}
	}
	data, err := json.Marshal(schema)
	if err != nil {
		return "", types.NewCLIConnectionErrorWithCause("failed to encode the OutputFormat schema", err)
	}
	return string(data), nil
}

// joinStrings joins strings with a separator (avoiding strings import)
func joinStrings(strs []string, sep string) string {
	if len(strs) == 0 {
		return ""
	}
	result := strs[0]
	for i := 1; i < len(strs); i++ {
		result += sep + strs[i]
	}
	return result
}

// Close terminates the subprocess and cleans up all resources.
// It attempts to gracefully shut down the subprocess with a timeout.
func (t *SubprocessCLITransport) Close(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.cmd == nil {
		return nil // Not connected
	}

	t.logger.Debug("Closing CLI subprocess...")
	t.ready = false

	// Cancel the context to stop goroutines
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}

	// Close stdin to signal end of input
	if t.stdin != nil {
		_ = t.stdin.Close()
		t.stdin = nil
	}

	// Wait for process to exit (with context timeout)
	if t.exited == nil {
		return nil // the process never started
	}
	t.startWait()

	select {
	case <-ctx.Done():
		// Timeout - kill the process
		if t.cmd.Process != nil {
			_ = t.cmd.Process.Kill()
		}
		<-t.exited
		return types.NewProcessError("subprocess did not exit gracefully, killed")

	case <-t.exited:
		// Process exited
		if err := t.waitErr; err != nil {
			if t.ctx != nil && t.ctx.Err() != nil && isShutdownByCancel(err) {
				t.logger.Debug("CLI subprocess stopped by close: %v", err)
				return nil
			}
			if exitErr, ok := err.(*exec.ExitError); ok {
				return types.NewProcessErrorWithCode(
					"subprocess exited with error",
					exitErr.ExitCode(),
				)
			}
			return types.NewProcessErrorWithCause("subprocess exited with error", err)
		}
		return nil
	}
}

// isShutdownByCancel reports whether a Wait error is the expected result of
// cancelling the command's context. The CLI runs under exec.CommandContext and
// Close cancels that context before waiting, so Close kills the CLI itself:
// Wait then reports a signal death (ExitCode -1), or, if the CLI had exited on
// its own a moment earlier, the context error. Reporting either used to log
// "subprocess exited with error (exit code: -1)" on every normal close. A real
// failure, such as a non-zero exit status, is still reported.
func isShutdownByCancel(err error) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode() == -1
	}
	return errors.Is(err, context.Canceled)
}

// OnError stores an error that occurred during transport operation.
// This allows errors from the reading loop to be retrieved later.
func (t *SubprocessCLITransport) OnError(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.err == nil {
		t.err = err
	}
}

// IsReady returns true if the transport is ready for communication.
func (t *SubprocessCLITransport) IsReady() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.ready
}

// GetError returns any error that occurred during transport operation.
// This is useful for checking if an error occurred in the reading loop.
func (t *SubprocessCLITransport) GetError() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.err
}

// readStderr reads stderr output in a goroutine for debugging.
// This is a helper function for monitoring subprocess errors.
// It also parses known error patterns and stores them as typed errors.
func (t *SubprocessCLITransport) readStderr(ctx context.Context) {
	if t.stderrDone != nil {
		defer close(t.stderrDone)
	}
	if t.stderr == nil {
		return
	}

	// Determine if file logging is enabled via StderrLogFile option
	var logFile *os.File
	if t.options != nil && t.options.StderrLogFile != nil {
		// Resolve log file path
		logPath := *t.options.StderrLogFile
		if logPath == "" {
			// Use default location
			homeDir, _ := os.UserHomeDir()
			logPath = fmt.Sprintf("%s/.claude/agents_server/cli_stderr.log", homeDir)
		}

		// Create parent directory if it doesn't exist
		logDir := filepath.Dir(logPath)
		if err := os.MkdirAll(logDir, 0750); err != nil { // #nosec G301 -- log directory only needs owner+group access
			fmt.Fprintf(os.Stderr,
				"[SDK] Failed to create stderr log directory %s: %v\n"+
					"Stderr file logging disabled. To fix, create directory:\n"+
					"  mkdir -p %s\n",
				logDir, err, logDir)
		} else {
			// Try to open log file
			var err error
			logFile, err = os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600) // #nosec G302 G304 -- logPath is constructed from known safe paths
			if err != nil {
				fmt.Fprintf(os.Stderr,
					"[SDK] Failed to open stderr log file %s: %v\n"+
						"Stderr file logging disabled. Possible fixes:\n"+
						"  1. Ensure directory exists: mkdir -p %s\n"+
						"  2. Check file permissions: chmod 644 %s\n"+
						"  3. Use custom path: opts.WithCustomStderrLogFile(\"/path/to/file.log\")\n",
					logPath, err, logDir, logPath)
			} else {
				t.logger.Debug("Stderr file logging enabled: %s", logPath)
			}
		}
	}

	// Ensure cleanup if file was opened
	if logFile != nil {
		defer func() {
			_ = logFile.Close()
		}()
	}

	reader := NewJSONLineReaderWithSize(t.stderr, t.maxBufferSize())
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		line, err := reader.ReadLine()
		if err != nil {
			var tooLong *LineTooLongError
			if errors.As(err, &tooLong) {
				// Skip the oversized line instead of abandoning stderr, which
				// would also silently switch off session-not-found detection.
				t.logger.Warning("Dropped a %d-byte line from CLI stderr: it exceeds the %d-byte limit", tooLong.Size, tooLong.MaxSize)
				continue
			}
			return
		}

		// Process stderr output
		if len(line) > 0 {
			stderrText := string(line)

			// Keep the end of stderr to explain a failed exit
			t.mu.Lock()
			t.stderrTail = append(t.stderrTail, truncateLine(stderrText))
			if extra := len(t.stderrTail) - stderrTailLines; extra > 0 {
				t.stderrTail = t.stderrTail[extra:]
			}
			t.mu.Unlock()

			// Write to log file if enabled and file is open
			if logFile != nil {
				_, _ = fmt.Fprintf(logFile, "[Claude CLI stderr]: %s\n", stderrText)
				_ = logFile.Sync() // Flush to disk immediately
			}

			// Call stderr callback if configured (for runtime control)
			if t.options != nil && t.options.Stderr != nil {
				t.options.Stderr(stderrText)
			}

			// Parse known error patterns and create typed errors
			t.parseStderrError(stderrText)
		}
	}
}

// truncateLine bounds one quoted stderr line.
func truncateLine(line string) string {
	const limit = 500
	if len(line) <= limit {
		return line
	}
	return strings.ToValidUTF8(line[:limit], "") + "..."
}

// parseStderrError parses stderr text for known error patterns and stores typed errors.
func (t *SubprocessCLITransport) parseStderrError(stderrText string) {
	// Check for "No conversation found with session ID:" error
	if matched, sessionID := extractSessionNotFoundError(stderrText); matched {
		// Create typed error
		err := types.NewSessionNotFoundError(
			sessionID,
			"Claude CLI could not find this conversation. It may have been deleted or the CLI was reinstalled.",
		)

		// Store error for retrieval
		t.OnError(err)

		// Log it
		t.logger.Error("Claude session not found: %s", sessionID)
	}
}

// extractSessionNotFoundError checks if the stderr text contains a session not found error.
// Returns (true, sessionID) if matched, (false, "") otherwise.
func extractSessionNotFoundError(stderrText string) (bool, string) {
	// Pattern: "No conversation found with session ID: <uuid>"
	// Example: "No conversation found with session ID: 8587b432-e504-42c8-b9a7-e3fd0b4b2c60"
	const pattern = "No conversation found with session ID:"

	if idx := findSubstring(stderrText, pattern); idx >= 0 {
		// Extract session ID after the pattern
		sessionIDStart := idx + len(pattern)
		if sessionIDStart < len(stderrText) {
			// Trim whitespace and extract the session ID
			remaining := stderrText[sessionIDStart:]
			sessionID := trimWhitespace(remaining)
			// Session ID is the first token (UUID format)
			if len(sessionID) > 0 {
				// Take everything up to the first whitespace or end of string
				endIdx := 0
				for endIdx < len(sessionID) && !isWhitespace(rune(sessionID[endIdx])) {
					endIdx++
				}
				sessionID = sessionID[:endIdx]
				return true, sessionID
			}
		}
	}

	return false, ""
}

// Helper functions for string parsing

func findSubstring(s, substr string) int {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}

func trimWhitespace(s string) string {
	start := 0
	for start < len(s) && isWhitespace(rune(s[start])) {
		start++
	}
	end := len(s)
	for end > start && isWhitespace(rune(s[end-1])) {
		end--
	}
	return s[start:end]
}

func isWhitespace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r'
}

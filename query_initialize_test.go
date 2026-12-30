package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// fakeCLI writes a stand-in CLI. It records its arguments and every stdin line
// under the returned directory, answers initialize, and runs onPrompt (shell)
// when the prompt arrives.
func fakeCLI(t *testing.T, onPrompt string) (path, dir string) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	dir = t.TempDir()
	path = filepath.Join(dir, "fake-cli")
	script := `#!/bin/sh
dir='` + dir + `'
for arg in "$@"; do printf '%s\n' "$arg" >> "$dir/args"; done
next() { IFS= read -r line || return 1; printf '%s\n' "$line" >> "$dir/stdin"; }
result() { echo '{"type":"result","subtype":"success","is_error":false,"duration_ms":1,"duration_api_ms":1,"num_turns":1,"session_id":"s"}'; }
while next; do
  case "$line" in
    *'"subtype":"initialize"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$id" ;;
    *'"type":"user"'*)
      ` + onPrompt + `
      ;;
  esac
done
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write stand-in CLI: %v", err)
	}
	return path, dir
}

// recordedLines reads a file the stand-in CLI recorded.
func recordedLines(t *testing.T, dir, name string) []string {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("open recording: %v", err)
	}
	defer func() { _ = f.Close() }()
	var lines []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines
}

func runQuery(t *testing.T, opts *types.ClaudeAgentOptions) []types.Message {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	messages, err := Query(ctx, "hi", opts)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	var got []types.Message
	for msg := range messages {
		got = append(got, msg)
	}
	if ctx.Err() != nil {
		t.Fatal("Query did not finish")
	}
	return got
}

// Query sends initialize, with hooks and agents, before the prompt.
func TestQuery_InitializesBeforePrompt(t *testing.T) {
	cli, dir := fakeCLI(t, "result")
	hook := func(context.Context, interface{}, *string, types.HookContext) (interface{}, error) {
		return map[string]interface{}{}, nil
	}
	opts := types.NewClaudeAgentOptions().WithCLIPath(cli).
		WithHook(types.HookEventPreToolUse, types.HookMatcher{Hooks: []types.HookCallbackFunc{hook}}).
		WithAgent("reviewer", types.AgentDefinition{Description: "d", Prompt: "p"})

	if got := runQuery(t, opts); len(got) != 1 {
		t.Errorf("got %d messages, want only the result", len(got))
	}

	lines := recordedLines(t, dir, "stdin")
	if len(lines) != 2 {
		t.Fatalf("CLI read %d lines, want initialize then the prompt: %v", len(lines), lines)
	}
	var first struct {
		Request struct {
			Subtype string                 `json:"subtype"`
			Hooks   map[string]interface{} `json:"hooks"`
			Agents  map[string]interface{} `json:"agents"`
		} `json:"request"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("decode first line: %v", err)
	}
	if first.Request.Subtype != "initialize" || first.Request.Hooks["PreToolUse"] == nil || first.Request.Agents["reviewer"] == nil {
		t.Errorf("first line does not register the hook and agent: %s", lines[0])
	}
}

// A hook and CanUseTool passed to Query are called and answered.
func TestQuery_RunsCallbacks(t *testing.T) {
	cli, dir := fakeCLI(t, `
      echo '{"type":"control_request","request_id":"h","request":{"subtype":"hook_callback","callback_id":"hook_1","input":{}}}'
      next
      echo '{"type":"control_request","request_id":"p","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"}}}'
      next
      result`)
	hookCalls, permissionCalls := make(chan struct{}, 1), make(chan string, 1)
	opts := types.NewClaudeAgentOptions().WithCLIPath(cli).
		WithHook(types.HookEventPreToolUse, types.HookMatcher{Hooks: []types.HookCallbackFunc{
			func(context.Context, interface{}, *string, types.HookContext) (interface{}, error) {
				hookCalls <- struct{}{}
				return map[string]interface{}{}, nil
			}}}).
		WithCanUseTool(func(_ context.Context, tool string, _ map[string]interface{}, _ types.ToolPermissionContext) (interface{}, error) {
			permissionCalls <- tool
			return types.PermissionResultDeny{Behavior: "deny", Message: "no"}, nil
		})

	runQuery(t, opts)

	if len(hookCalls) != 1 {
		t.Error("hook was not called")
	}
	if len(permissionCalls) != 1 {
		t.Error("CanUseTool was not called")
	}
	args := recordedLines(t, dir, "args")
	routed := false
	for i, arg := range args {
		routed = routed || (arg == "--permission-prompt-tool" && i+1 < len(args) && args[i+1] == "stdio")
	}
	if !routed {
		t.Errorf("permission prompts are not routed to the SDK: %v", args)
	}
	if opts.PermissionPromptToolName != nil {
		t.Error("Query changed the caller's options")
	}
}

func TestQuery_ConflictingPermissionOptions(t *testing.T) {
	opts := types.NewClaudeAgentOptions().WithCLIPath("/bin/echo").WithPermissionPromptToolName("tool").
		WithCanUseTool(func(context.Context, string, map[string]interface{}, types.ToolPermissionContext) (interface{}, error) {
			return types.PermissionResultAllow{}, nil
		})
	if _, err := Query(context.Background(), "hi", opts); err == nil {
		t.Error("expected an error for CanUseTool with PermissionPromptToolName")
	}
}

// A CLI that exits during the handshake is reported at once, although the
// context has no deadline.
func TestInitialize_CLIExitsFailsFast(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	cli := filepath.Join(t.TempDir(), "dying-cli")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nread -r line\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write stand-in CLI: %v", err)
	}
	opts := types.NewClaudeAgentOptions().WithCLIPath(cli)
	calls := map[string]func() error{
		"Query": func() error {
			_, err := Query(context.Background(), "hi", opts)
			return err
		},
		"Client": func() error {
			client, err := NewClient(context.Background(), opts)
			if err != nil {
				return err
			}
			return client.Connect(context.Background())
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- call() }()
			select {
			case err := <-done:
				if err == nil {
					t.Error("expected an error")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("still waiting for a CLI that exited")
			}
		})
	}
}

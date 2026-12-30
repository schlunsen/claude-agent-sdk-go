package claude

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/schlunsen/claude-agent-sdk-go/types"
)

const errorResult = `echo '{"type":"result","subtype":"error_max_turns","is_error":true,"duration_ms":1,"duration_api_ms":1,"num_turns":1,"session_id":"s","errors":["Reached maximum number of turns"],"terminal_reason":"max_turns"}'`

// queryFailure returns the error on the final message of a Query.
func queryFailure(t *testing.T, onPrompt string) error {
	t.Helper()
	cli, _ := fakeCLI(t, onPrompt)
	got := runQuery(t, types.NewClaudeAgentOptions().WithCLIPath(cli))
	if len(got) == 0 {
		t.Fatal("no messages: the failure was not reported")
	}
	last, ok := got[len(got)-1].(*types.ErrorMessage)
	if !ok {
		t.Fatalf("last message is %T, want *types.ErrorMessage", got[len(got)-1])
	}
	return last.Err
}

func TestQuery_ReportsCrash(t *testing.T) {
	err := queryFailure(t, "echo 'out of cheese' >&2; exit 3")
	var process *types.ProcessError
	if !errors.As(err, &process) || process.ExitCode != 3 || !strings.Contains(process.Stderr, "out of cheese") {
		t.Errorf("err = %v, want a ProcessError with exit code 3 and the stderr text", err)
	}
	if types.IsResultError(err) {
		t.Error("a crash without an error result must not be a ResultError")
	}
}

func TestQuery_ReportsErrorResult(t *testing.T) {
	err := queryFailure(t, errorResult+"; exit 1")
	var result *types.ResultError
	if !errors.As(err, &result) {
		t.Fatalf("err = %v, want a ResultError", err)
	}
	if reason := result.Result.TerminalReason; reason == nil || *reason != "max_turns" {
		t.Errorf("terminal reason = %v, want max_turns", reason)
	}
	if !strings.Contains(err.Error(), "Reached maximum number of turns") || !types.IsProcessError(err) {
		t.Errorf("err = %v, want the CLI's text and a wrapped ProcessError", err)
	}
}

// Activity after an error result means the exit is a new failure.
func TestQuery_CrashAfterLaterActivityIsNotResultError(t *testing.T) {
	err := queryFailure(t, errorResult+`; echo '{"type":"system","subtype":"init"}'; exit 1`)
	if types.IsResultError(err) {
		t.Errorf("err = %v, want a plain ProcessError", err)
	}
}

func TestClient_ErrAfterCrash(t *testing.T) {
	cli, _ := fakeCLI(t, "echo boom >&2; exit 2")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := NewClient(ctx, types.NewClaudeAgentOptions().WithCLIPath(cli))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := client.Err(); err != nil {
		t.Errorf("Err() = %v while the CLI runs, want nil", err)
	}
	if err := client.Query(ctx, "hi"); err != nil {
		t.Fatalf("Query: %v", err)
	}
	for msg := range client.ReceiveResponse(ctx) {
		t.Errorf("unexpected message %T", msg)
	}
	if err := client.Err(); !types.IsProcessError(err) {
		t.Errorf("Err() = %v, want a ProcessError", err)
	}
	_ = client.Close(ctx)
	if err := client.Err(); !types.IsProcessError(err) {
		t.Errorf("Err() after Close = %v, want the same error", err)
	}
}

func TestClient_ErrNilAfterClose(t *testing.T) {
	cli, _ := fakeCLI(t, "result")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := NewClient(ctx, types.NewClaudeAgentOptions().WithCLIPath(cli))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := client.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err := client.Err(); err != nil {
		t.Errorf("Err() = %v after the caller closed the client, want nil", err)
	}
}

func TestErrorMessage_MarshalJSON(t *testing.T) {
	data, err := json.Marshal(&types.ErrorMessage{Type: "error", Err: errors.New("boom")})
	if err != nil || string(data) != `{"error":"boom","type":"error"}` {
		t.Errorf("got %s, %v", data, err)
	}
}

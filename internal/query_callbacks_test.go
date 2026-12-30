package internal

import (
	"context"
	"testing"
	"time"

	"github.com/schlunsen/claude-agent-sdk-go/internal/log"
	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// runHook sends a hook_callback request to a callback that returns output.
func runHook(t *testing.T, request map[string]interface{}, output interface{}) (map[string]interface{}, *string, error) {
	t.Helper()
	q := NewQuery(context.Background(), newMockTransport(), types.NewClaudeAgentOptions(), log.NewLogger(false), true)
	var gotID *string
	request["callback_id"] = q.registerHookCallback(func(_ context.Context, _ interface{}, id *string, _ types.HookContext) (interface{}, error) {
		gotID = id
		return output, nil
	})
	response, err := q.handleHookCallback(context.Background(), request)
	return response, gotID, err
}

func TestHookCallbackToolUseID(t *testing.T) {
	empty := map[string]interface{}{}
	if _, id, err := runHook(t, map[string]interface{}{"tool_use_id": "toolu_1"}, empty); err != nil || id == nil || *id != "toolu_1" {
		t.Errorf("toolUseID = %v, err = %v", id, err)
	}
	if _, id, err := runHook(t, map[string]interface{}{"tool_use_id": nil}, empty); err != nil || id != nil {
		t.Errorf("without an ID: toolUseID = %v, err = %v", id, err)
	}
}

func TestHookCallbackOutputs(t *testing.T) {
	reason, decision := "no", "deny"
	sync := types.SyncHookJSONOutput{
		Reason: &reason,
		HookSpecificOutput: &types.PreToolUseHookSpecificOutput{
			HookEventName:      "PreToolUse",
			PermissionDecision: &decision,
		},
	}
	async := types.AsyncHookJSONOutput{Async: true}

	for name, output := range map[string]interface{}{"value": sync, "pointer": &sync} {
		response, _, err := runHook(t, map[string]interface{}{}, output)
		specific, _ := response["hookSpecificOutput"].(map[string]interface{})
		if err != nil || response["reason"] != "no" || specific["permissionDecision"] != "deny" {
			t.Errorf("sync %s: response = %v, err = %v", name, response, err)
		}
	}
	for name, output := range map[string]interface{}{"value": async, "pointer": &async} {
		if response, _, err := runHook(t, map[string]interface{}{}, output); err != nil || response["async"] != true {
			t.Errorf("async %s: response = %v, err = %v", name, response, err)
		}
	}

	if response, _, err := runHook(t, map[string]interface{}{}, map[string]interface{}(nil)); err != nil || response == nil {
		t.Errorf("nil map: response = %v, err = %v, want an empty object", response, err)
	}
	for name, output := range map[string]interface{}{
		"nil":               nil,
		"nil sync pointer":  (*types.SyncHookJSONOutput)(nil),
		"nil async pointer": (*types.AsyncHookJSONOutput)(nil),
		"unsupported type":  "allow",
	} {
		if response, _, err := runHook(t, map[string]interface{}{}, output); err == nil {
			t.Errorf("%s: response = %v, want an error", name, response)
		}
	}
}

func TestPermissionDenyMessage(t *testing.T) {
	const fallback = "Permission to use Bash has been denied."
	for _, tt := range []struct {
		result interface{}
		want   string
	}{
		{types.PermissionResultDeny{}, fallback},
		{&types.PermissionResultDeny{Message: " \n"}, fallback},
		{&types.PermissionResultDeny{Message: "Not now"}, "Not now"},
	} {
		opts := types.NewClaudeAgentOptions().WithCanUseTool(
			func(context.Context, string, map[string]interface{}, types.ToolPermissionContext) (interface{}, error) {
				return tt.result, nil
			})
		q := NewQuery(context.Background(), newMockTransport(), opts, log.NewLogger(false), true)
		response, err := q.handlePermissionRequest(context.Background(), map[string]interface{}{
			"tool_name": "Bash", "input": map[string]interface{}{},
		})
		if err != nil || response["behavior"] != "deny" || response["message"] != tt.want {
			t.Errorf("%#v: response = %v, err = %v", tt.result, response, err)
		}
	}
}

func TestInitializeAgentKeys(t *testing.T) {
	turns, timeout, mode := 4, 30.0, types.SubagentExecutionModeParallel
	request := initializeRequestFor(t, types.NewClaudeAgentOptions().WithAgent("a", types.AgentDefinition{
		Description: "d", Prompt: "p", MaxTurns: &turns, Timeout: &timeout, ExecutionMode: &mode,
	}))
	agents, _ := request["agents"].(map[string]interface{})
	agent, _ := agents["a"].(map[string]interface{})
	if agent["maxTurns"] != float64(4) {
		t.Errorf("maxTurns = %v", agent["maxTurns"])
	}
	for _, key := range []string{"max_turns", "timeout", "execution_mode"} {
		if _, sent := agent[key]; sent {
			t.Errorf("%s should not be sent: %v", key, agent)
		}
	}
}

func TestGetServerInfoReturnsInitializeResult(t *testing.T) {
	ctx := context.Background()
	transport := newMockTransport()
	q := NewQuery(ctx, transport, types.NewClaudeAgentOptions(), log.NewLogger(false), true)
	if _, err := q.GetServerInfo(ctx); err == nil {
		t.Error("no error before initialize")
	}

	q.mu.Lock()
	q.initialized = true
	q.initializeResult = map[string]interface{}{"output_style": "default"}
	q.mu.Unlock()
	info, err := q.GetServerInfo(ctx)
	if err != nil || info["output_style"] != "default" {
		t.Errorf("info = %v, err = %v", info, err)
	}
	if sent := transport.getWrittenData(); len(sent) != 0 {
		t.Errorf("GetServerInfo sent %v", sent)
	}
}

// A cancelled request must stop its callback, get no reply and stay out of the
// consumer's stream.
func TestControlCancelRequest(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	opts := types.NewClaudeAgentOptions().WithCanUseTool(
		func(ctx context.Context, _ string, _ map[string]interface{}, _ types.ToolPermissionContext) (interface{}, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return types.PermissionResultAllow{}, nil
		})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	transport := newMockTransport()
	q := NewQuery(ctx, transport, opts, log.NewLogger(false), true)
	if err := q.Start(ctx); err != nil {
		t.Fatal(err)
	}
	send := func(frame string) {
		msg, err := types.UnmarshalMessage([]byte(frame))
		if err != nil {
			t.Fatal(err)
		}
		transport.messagesChan <- msg
	}
	send(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{}}}`)
	<-started
	send(`{"type":"keep_alive"}`)
	send(`{"type":"control_cancel_request","request_id":"r1"}`)
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("the callback was not cancelled")
	}
	send(`{"type":"result","subtype":"success","session_id":"s"}`)
	select {
	case msg := <-q.GetMessages(ctx):
		if _, ok := msg.(*types.ResultMessage); !ok {
			t.Errorf("the consumer got %#v", msg)
		}
	case <-ctx.Done():
		t.Fatal("no result")
	}
	// The handler goroutine may still be finishing; give a wrong reply time.
	time.Sleep(50 * time.Millisecond)
	if sent := transport.getWrittenData(); len(sent) != 0 {
		t.Errorf("replied to a cancelled request: %v", sent)
	}
}

func TestUpdatedPermissionsDefaultToSession(t *testing.T) {
	updates := []types.PermissionUpdate{{Type: "addDirectories", Directories: []string{"/a"}}}
	opts := types.NewClaudeAgentOptions().WithCanUseTool(
		func(context.Context, string, map[string]interface{}, types.ToolPermissionContext) (interface{}, error) {
			return types.PermissionResultAllow{UpdatedPermissions: updates}, nil
		})
	q := NewQuery(context.Background(), newMockTransport(), opts, log.NewLogger(false), true)
	response, err := q.handlePermissionRequest(context.Background(), map[string]interface{}{
		"tool_name": "Bash", "input": map[string]interface{}{},
	})
	if err != nil {
		t.Fatal(err)
	}
	sent, _ := response["updatedPermissions"].([]types.PermissionUpdate)
	if len(sent) != 1 || sent[0].Destination == nil || *sent[0].Destination != types.DestinationSession {
		t.Errorf("updatedPermissions = %+v", sent)
	}
	if updates[0].Destination != nil {
		t.Error("the caller's update was modified")
	}
}

func TestInitializeAgentWithoutTools(t *testing.T) {
	request := initializeRequestFor(t, types.NewClaudeAgentOptions().
		WithAgent("none", types.AgentDefinition{Description: "d", Prompt: "p", Tools: []string{}}).
		WithAgent("unset", types.AgentDefinition{Description: "d", Prompt: "p"}))
	agents, _ := request["agents"].(map[string]interface{})
	none, _ := agents["none"].(map[string]interface{})
	if tools, ok := none["tools"].([]interface{}); !ok || len(tools) != 0 {
		t.Errorf("tools = %v, want an empty list", none["tools"])
	}
	unset, _ := agents["unset"].(map[string]interface{})
	if tools, sent := unset["tools"]; sent {
		t.Errorf("tools = %v, want none sent", tools)
	}
}

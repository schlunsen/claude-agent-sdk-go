package internal

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/schlunsen/claude-agent-sdk-go/internal/log"
	"github.com/schlunsen/claude-agent-sdk-go/types"
)

func mcpRequest(server string, message map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{"subtype": "mcp_message", "server_name": server, "message": message}
}

// NewQuery registers in-process servers from the options under their map key
// and keeps stdin open for them.
func TestNewQueryRegistersSDKMCPServers(t *testing.T) {
	server, err := types.NewSDKMCPServer("calculator", types.Tool{
		Name:    "add",
		Handler: func(context.Context, map[string]any) (any, error) { return "3", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := types.NewClaudeAgentOptions().WithMcpServers(map[string]interface{}{
		"calc":     server,
		"external": types.McpHTTPServerConfig{Type: "http", URL: "http://x"},
	})
	q := NewQuery(context.Background(), newMockTransport(), opts, log.NewLogger(false), true)

	if !q.run.isBidirectional() {
		t.Error("run is not bidirectional: stdin would close before the CLI calls the server")
	}
	if len(q.mcpServers) != 1 {
		t.Errorf("registered %d servers, want 1", len(q.mcpServers))
	}
	got, err := q.handleMCPMessage(context.Background(), mcpRequest("calc", map[string]interface{}{
		"jsonrpc": "2.0", "id": float64(1), "method": "tools/call",
		"params": map[string]interface{}{"name": "add"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["mcp_response"].(map[string]interface{})["result"]; !ok {
		t.Errorf("tools/call response = %v, want a result", got)
	}
}

func TestExternalMcpServersAreNotBidirectional(t *testing.T) {
	opts := types.NewClaudeAgentOptions().WithMcpServers(map[string]interface{}{
		"external": types.McpHTTPServerConfig{Type: "http", URL: "http://x"},
	})
	q := NewQuery(context.Background(), newMockTransport(), opts, log.NewLogger(false), true)
	if q.run.isBidirectional() {
		t.Error("external servers do not need stdin")
	}
}

// toolsOnlyServer is a custom server that knows no method at all.
type toolsOnlyServer struct{ mockMCPServer }

func (s *toolsOnlyServer) HandleMessage(message map[string]interface{}) (map[string]interface{}, error) {
	return map[string]interface{}{
		"jsonrpc": "2.0", "id": message["id"],
		"error": map[string]interface{}{"code": -32601, "message": "Method not found"},
	}, nil
}

func TestCustomMCPServerGetsDefaultHandshake(t *testing.T) {
	server := &toolsOnlyServer{mockMCPServer{name: "custom", version: "2"}}
	got, err := callMCPServer(context.Background(), server, map[string]interface{}{"id": 1, "method": "initialize"})
	if err != nil {
		t.Fatal(err)
	}
	result, _ := got["result"].(map[string]interface{})
	info, _ := result["serverInfo"].(map[string]interface{})
	if info["name"] != "custom" || info["version"] != "2" {
		t.Errorf("initialize response = %v", got)
	}

	got, err = callMCPServer(context.Background(), server, map[string]interface{}{"id": 2, "method": "tools/list"})
	if err != nil || got["error"] == nil {
		t.Errorf("tools/list = %v, %v; want the server's own error", got, err)
	}
}

func TestMCPNotificationIsAcknowledged(t *testing.T) {
	got, err := callMCPServer(context.Background(), &toolsOnlyServer{}, map[string]interface{}{"method": "notifications/initialized"})
	if err != nil {
		t.Fatal(err)
	}
	if got["error"] != nil || got["result"] == nil {
		t.Errorf("acknowledgement = %v, want an empty result", got)
	}
}

// Stopping the query cancels a tool that is still running.
func TestToolContextCancelledOnStop(t *testing.T) {
	started := make(chan struct{})
	ended := make(chan error, 1)
	server, err := types.NewSDKMCPServer("s", types.Tool{
		Name: "wait",
		Handler: func(ctx context.Context, _ map[string]any) (any, error) {
			close(started)
			select {
			case <-ctx.Done():
				ended <- ctx.Err()
			case <-time.After(5 * time.Second):
				ended <- errors.New("not cancelled")
			}
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	opts := types.NewClaudeAgentOptions().WithMcpServers(map[string]interface{}{"s": server})
	q := NewQuery(ctx, newMockTransport(), opts, log.NewLogger(false), true)
	if err := q.Start(ctx); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = q.handleMCPMessage(context.Background(), mcpRequest("s", map[string]interface{}{
			"id": 1, "method": "tools/call", "params": map[string]interface{}{"name": "wait"},
		}))
	}()
	<-started
	if err := q.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Errorf("handler context ended with %v, want context.Canceled", err)
	}
}

package internal

import (
	"context"

	"github.com/schlunsen/claude-agent-sdk-go/internal/transport"
	"github.com/schlunsen/claude-agent-sdk-go/types"
)

const jsonRPCMethodNotFound = -32601

// registerSDKMCPServers makes the in-process servers in
// ClaudeAgentOptions.McpServers reachable for the CLI's mcp_message requests.
func (q *Query) registerSDKMCPServers(opts *types.ClaudeAgentOptions) {
	if opts == nil || opts.McpServers == nil {
		return
	}
	_, instances, _ := transport.SplitMcpServers(opts.McpServers)
	for name, server := range instances {
		q.AddMCPServer(name, server)
	}
}

// callMCPServer delivers one JSON-RPC message to an in-process server. A
// notification has no reply, but the control request that carried it still
// expects an acknowledgement, so whatever the server returns is replaced.
func callMCPServer(ctx context.Context, server types.MCPServer, message map[string]interface{}) (map[string]interface{}, error) {
	var response map[string]interface{}
	var err error
	if withContext, ok := server.(types.MCPServerWithContext); ok {
		response, err = withContext.HandleMessageContext(ctx, message)
	} else {
		response, err = server.HandleMessage(message)
	}

	if _, isRequest := message["id"]; !isRequest {
		return map[string]interface{}{
			"jsonrpc": "2.0",
			"result":  map[string]interface{}{},
		}, nil
	}

	// A custom server may implement only the tools methods. The handshake is
	// then answered for it: without one the CLI marks the server as failed.
	if message["method"] == "initialize" && (err != nil || response == nil || isMethodNotFound(response)) {
		return types.MCPInitializeResponse(server, message), nil
	}
	return response, err
}

// isMethodNotFound reports whether a JSON-RPC response is a "method not found"
// error.
func isMethodNotFound(response map[string]interface{}) bool {
	rpcError, ok := response["error"].(map[string]interface{})
	if !ok {
		return false
	}
	switch code := rpcError["code"].(type) {
	case int:
		return code == jsonRPCMethodNotFound
	case float64:
		return code == jsonRPCMethodNotFound
	}
	return false
}

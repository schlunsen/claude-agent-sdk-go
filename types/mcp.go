package types

import (
	"context"
	"encoding/json"
)

// ToolHandler defines the function signature for MCP tool handlers.
// It receives the context and tool arguments, and returns the tool result or an error.
type ToolHandler func(ctx context.Context, args map[string]any) (any, error)

// ToolAnnotations provides metadata about a tool's behavior and side effects.
// These annotations help Claude understand when and how to use tools.
type ToolAnnotations struct {
	ReadOnly           *bool `json:"readOnly,omitempty"`           // Tool only reads data (no side effects)
	Destructive        *bool `json:"destructive,omitempty"`        // Tool may cause irreversible changes
	OpenWorld          *bool `json:"openWorld,omitempty"`          // Tool interacts with external systems
	MaxResultSizeChars *int  `json:"maxResultSizeChars,omitempty"` // Maximum result size before spilling to storage
}

// mcpHints returns the annotations under the names the MCP specification uses
// in tools/list. (The JSON tags match the CLI's MCP status response instead.)
func (a *ToolAnnotations) mcpHints() map[string]interface{} {
	hints := map[string]interface{}{}
	if a.ReadOnly != nil {
		hints["readOnlyHint"] = *a.ReadOnly
	}
	if a.Destructive != nil {
		hints["destructiveHint"] = *a.Destructive
	}
	if a.OpenWorld != nil {
		hints["openWorldHint"] = *a.OpenWorld
	}
	return hints
}

// Tool represents an MCP tool that can be called by Claude.
// This is used with the MCP server factory to simplify tool registration.
type Tool struct {
	// Name is the unique identifier for this tool (e.g., "add", "greet", "calculator").
	// Must not contain spaces or special characters.
	Name string

	// Description is a human-readable description of what this tool does.
	// This is shown to Claude when deciding whether to use the tool.
	Description string

	// InputSchema is an optional JSON Schema (as a map) describing the tool's input parameters.
	// If nil, the tool is listed as taking an object with no described properties.
	// The SDK does not validate arguments against it.
	//
	// Example:
	//  map[string]interface{}{
	//    "type": "object",
	//    "properties": map[string]interface{}{
	//      "name": map[string]interface{}{"type": "string"},
	//      "age": map[string]interface{}{"type": "number"},
	//    },
	//    "required": []string{"name"},
	//  }
	InputSchema map[string]interface{}

	// Annotations provides metadata about the tool's behavior (readOnly, destructive, openWorld).
	// These help Claude understand the tool's side effects and usage constraints.
	Annotations *ToolAnnotations

	// Handler is the function that executes when Claude calls this tool.
	// It receives the tool arguments and should return either:
	// - A map[string]interface{} with the result
	// - A string with the result
	// - An error if tool execution fails
	//
	// The handler should be designed to be idempotent and handle concurrent calls.
	Handler ToolHandler
}

// Validate checks if the Tool configuration is valid.
// Returns an error if the tool is misconfigured.
func (t *Tool) Validate() error {
	if t.Name == "" {
		return NewValidationError("tool name is required")
	}
	if t.Handler == nil {
		return NewValidationError("tool handler is required")
	}
	return nil
}

// SDKMCPServer is a simple MCP server implementation created by the factory function.
// It handles JSON-RPC 2.0 message routing for the initialize, ping, tools/list
// and tools/call methods.
type SDKMCPServer struct {
	name      string
	version   string
	tools     map[string]*Tool
	toolOrder []string // preserves insertion order for deterministic listing
}

// Name returns the server name.
func (s *SDKMCPServer) Name() string {
	return s.name
}

// Version returns the server version.
func (s *SDKMCPServer) Version() string {
	return s.version
}

// HandleMessage handles incoming JSON-RPC 2.0 messages.
// It routes messages to the appropriate handler.
func (s *SDKMCPServer) HandleMessage(message map[string]interface{}) (map[string]interface{}, error) {
	return s.HandleMessageContext(context.Background(), message)
}

// HandleMessageContext is HandleMessage with a context, which is passed on to
// tool handlers. It returns a nil response for notifications.
func (s *SDKMCPServer) HandleMessageContext(ctx context.Context, message map[string]interface{}) (map[string]interface{}, error) {
	// Extract the method field
	method, ok := message["method"].(string)
	if !ok {
		return s.errorResponse(message, -32600, "Invalid Request: missing or non-string method"), nil
	}

	// Notifications (notifications/initialized, for one) get no reply.
	if _, isRequest := message["id"]; !isRequest {
		return nil, nil
	}

	// Route to appropriate handler
	switch method {
	case "initialize":
		return MCPInitializeResponse(s, message), nil
	case "ping":
		return map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      message["id"],
			"result":  map[string]interface{}{},
		}, nil
	case "tools/list":
		return s.handleListTools(message)
	case "tools/call":
		return s.handleCallTool(ctx, message)
	default:
		return s.errorResponse(message, -32601, "Method not found: "+method), nil
	}
}

// defaultMCPProtocolVersion is offered when the client asks for a version this
// implementation does not know.
const defaultMCPProtocolVersion = "2025-11-25"

// supportedMCPProtocolVersions are the MCP revisions whose handshake and tools
// methods match what SDKMCPServer implements.
var supportedMCPProtocolVersions = map[string]bool{
	"2024-11-05":              true,
	"2025-03-26":              true,
	"2025-06-18":              true,
	defaultMCPProtocolVersion: true,
}

// MCPInitializeResponse builds the reply to an MCP "initialize" request for a
// server that offers tools. MCPServer implementations can use it to answer the
// handshake.
func MCPInitializeResponse(server MCPServer, request map[string]interface{}) map[string]interface{} {
	version := defaultMCPProtocolVersion
	if params, ok := request["params"].(map[string]interface{}); ok {
		if requested, ok := params["protocolVersion"].(string); ok && supportedMCPProtocolVersions[requested] {
			version = requested
		}
	}
	return map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      request["id"],
		"result": map[string]interface{}{
			"protocolVersion": version,
			"capabilities": map[string]interface{}{
				"tools": map[string]interface{}{},
			},
			"serverInfo": map[string]interface{}{
				"name":    server.Name(),
				"version": server.Version(),
			},
		},
	}
}

// objectSchema returns schema with the "type": "object" that MCP requires of
// an inputSchema, adding it if schema is nil or leaves it out.
func objectSchema(schema map[string]interface{}) map[string]interface{} {
	if _, ok := schema["type"]; ok {
		return schema
	}
	out := map[string]interface{}{"type": "object"}
	for key, value := range schema {
		out[key] = value
	}
	if _, ok := out["properties"]; !ok {
		out["properties"] = map[string]interface{}{}
	}
	return out
}

// handleListTools returns the list of available tools.
func (s *SDKMCPServer) handleListTools(message map[string]interface{}) (map[string]interface{}, error) {
	tools := make([]map[string]interface{}, 0, len(s.toolOrder))

	for _, name := range s.toolOrder {
		tool := s.tools[name]
		toolMap := map[string]interface{}{
			"name":        tool.Name,
			"description": tool.Description,
			"inputSchema": objectSchema(tool.InputSchema),
		}

		if tool.Annotations != nil {
			if hints := tool.Annotations.mcpHints(); len(hints) > 0 {
				toolMap["annotations"] = hints
			}
			// MCP clients drop annotations they do not know, so this one
			// travels in _meta.
			if size := tool.Annotations.MaxResultSizeChars; size != nil {
				toolMap["_meta"] = map[string]interface{}{"anthropic/maxResultSizeChars": *size}
			}
		}

		tools = append(tools, toolMap)
	}

	id := message["id"]
	return map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]interface{}{
			"tools": tools,
		},
	}, nil
}

// handleCallTool executes a tool and returns its result.
func (s *SDKMCPServer) handleCallTool(ctx context.Context, message map[string]interface{}) (map[string]interface{}, error) {
	// Extract tool name and arguments
	params, ok := message["params"].(map[string]interface{})
	if !ok {
		return s.errorResponse(message, -32602, "Invalid params: expected object"), nil
	}

	toolName, ok := params["name"].(string)
	if !ok {
		return s.errorResponse(message, -32602, "Invalid params: missing tool name"), nil
	}

	args, ok := params["arguments"].(map[string]interface{})
	if !ok {
		args = make(map[string]interface{})
	}

	// Find the tool
	tool, exists := s.tools[toolName]
	if !exists {
		return s.errorResponse(message, -32603, "Tool not found: "+toolName), nil
	}

	// Call the tool handler
	result, err := tool.Handler(ctx, args)
	if err != nil {
		// A failed tool is a result Claude can read, not a protocol error.
		return map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      message["id"],
			"result": map[string]interface{}{
				"content": []map[string]interface{}{{"type": "text", "text": err.Error()}},
				"isError": true,
			},
		}, nil
	}

	// Format the result as content blocks
	id := message["id"]
	content := s.formatResult(result)

	return map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]interface{}{
			"content": content,
		},
	}, nil
}

// formatResult converts a tool result into MCP content blocks.
func (s *SDKMCPServer) formatResult(result any) []map[string]interface{} {
	contentBlocks := make([]map[string]interface{}, 0)

	switch v := result.(type) {
	case string:
		// String result → text content block
		contentBlocks = append(contentBlocks, map[string]interface{}{
			"type": "text",
			"text": v,
		})
	case map[string]interface{}:
		// Map result → try to format as text or JSON
		if text, ok := v["text"].(string); ok {
			contentBlocks = append(contentBlocks, map[string]interface{}{
				"type": "text",
				"text": text,
			})
		} else {
			// Return as JSON text
			text := formatMapAsJSON(v)
			contentBlocks = append(contentBlocks, map[string]interface{}{
				"type": "text",
				"text": text,
			})
		}
	case []interface{}:
		// Array result → each item becomes a content block
		for _, item := range v {
			if m, ok := item.(map[string]interface{}); ok {
				contentBlocks = append(contentBlocks, m)
			}
		}
	default:
		// Unknown type → convert to string
		text := formatAsJSON(v)
		contentBlocks = append(contentBlocks, map[string]interface{}{
			"type": "text",
			"text": text,
		})
	}

	return contentBlocks
}

// errorResponse creates a JSON-RPC error response.
func (s *SDKMCPServer) errorResponse(message map[string]interface{}, code int, errMsg string) map[string]interface{} {
	id := message["id"]
	return map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]interface{}{
			"code":    code,
			"message": errMsg,
		},
	}
}

// formatAsJSON formats a value as JSON string.
func formatAsJSON(v interface{}) string {
	data, _ := marshalToJSON(v)
	return string(data)
}

// formatMapAsJSON formats a map as JSON string.
func formatMapAsJSON(m map[string]interface{}) string {
	data, _ := marshalToJSON(m)
	return string(data)
}

// marshalToJSON is a simple JSON marshaling helper.
func marshalToJSON(v interface{}) ([]byte, error) {
	return json.Marshal(v)
}

// McpServerConnectionStatus represents the connection state of an MCP server.
type McpServerConnectionStatus string

const (
	McpConnectionConnected McpServerConnectionStatus = "connected"
	McpConnectionFailed    McpServerConnectionStatus = "failed"
	McpConnectionNeedsAuth McpServerConnectionStatus = "needs-auth"
	McpConnectionPending   McpServerConnectionStatus = "pending"
	McpConnectionDisabled  McpServerConnectionStatus = "disabled"

	// Deprecated: the CLI does not report this status; see McpConnectionFailed
	// and McpConnectionDisabled.
	McpConnectionDisconnected McpServerConnectionStatus = "disconnected"
	// Deprecated: the CLI does not report this status; use McpConnectionPending.
	McpConnectionConnecting McpServerConnectionStatus = "connecting"
	// Deprecated: the CLI does not report this status; use McpConnectionFailed.
	McpConnectionError McpServerConnectionStatus = "error"
)

// McpToolInfo represents information about a tool provided by an MCP server.
type McpToolInfo struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// McpServerImplementation is the name and version a server reported about
// itself in the MCP handshake.
type McpServerImplementation struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// McpServerInfo represents the status of one configured MCP server.
type McpServerInfo struct {
	Name       string                    `json:"name"` // Server name as configured
	Status     McpServerConnectionStatus `json:"status"`
	ServerInfo *McpServerImplementation  `json:"serverInfo,omitempty"` // Available when connected
	Tools      []McpToolInfo             `json:"tools,omitempty"`      // Available when connected
	Error      *string                   `json:"error,omitempty"`      // Available when failed
	Config     map[string]interface{}    `json:"config,omitempty"`
	Scope      *string                   `json:"scope,omitempty"` // e.g. "project", "user", "local"
}

// McpStatusResponse is the shape of the map GetMcpStatus returns, for decoding
// it into typed values.
type McpStatusResponse struct {
	Servers []McpServerInfo `json:"mcpServers"`
}

// NewSDKMCPServer creates a new MCP server with the given name and tools.
//
// This factory function simplifies MCP server creation by handling JSON-RPC
// message routing and tool management automatically. Users only need to
// provide tool definitions and handlers.
//
// Example:
//
//	server, err := types.NewSDKMCPServer("calculator",
//	  types.Tool{
//	    Name: "add",
//	    Description: "Add two numbers",
//	    InputSchema: map[string]interface{}{
//	      "type": "object",
//	      "properties": map[string]interface{}{
//	        "a": map[string]interface{}{"type": "number"},
//	        "b": map[string]interface{}{"type": "number"},
//	      },
//	    },
//	    Handler: func(ctx context.Context, args map[string]any) (any, error) {
//	      a, _ := args["a"].(float64)
//	      b, _ := args["b"].(float64)
//	      return map[string]any{"result": a + b}, nil
//	    },
//	  },
//	)
//	if err != nil {
//	  panic(err)
//	}
//
//	opts := types.NewClaudeAgentOptions().
//	  WithMcpServers(map[string]interface{}{"calculator": server}).
//	  WithAllowedTools("mcp__calculator__add")
func NewSDKMCPServer(name string, tools ...Tool) (*SDKMCPServer, error) {
	if name == "" {
		return nil, NewValidationError("server name is required")
	}

	if len(tools) == 0 {
		return nil, NewValidationError("at least one tool is required")
	}

	// Build tool map and validate
	toolMap := make(map[string]*Tool)
	toolOrder := make([]string, 0, len(tools))
	for i := range tools {
		tool := &tools[i]

		// Validate tool
		if err := tool.Validate(); err != nil {
			return nil, err
		}

		// Check for duplicate tool names
		if _, exists := toolMap[tool.Name]; exists {
			return nil, NewValidationError("duplicate tool name: " + tool.Name)
		}

		toolMap[tool.Name] = tool
		toolOrder = append(toolOrder, tool.Name)
	}

	return &SDKMCPServer{
		name:      name,
		version:   "1.0.0", // Default version
		tools:     toolMap,
		toolOrder: toolOrder,
	}, nil
}

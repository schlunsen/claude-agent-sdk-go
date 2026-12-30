package types

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func protocolTestServer(t *testing.T) *SDKMCPServer {
	t.Helper()
	yes, size := true, 5000
	server, err := NewSDKMCPServer("srv", Tool{
		Name:        "fail",
		InputSchema: map[string]interface{}{"properties": map[string]interface{}{"a": map[string]interface{}{"type": "string"}}},
		Annotations: &ToolAnnotations{ReadOnly: &yes, MaxResultSizeChars: &size},
		Handler:     func(context.Context, map[string]any) (any, error) { return nil, errors.New("boom") },
	})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func mcpResult(t *testing.T, server *SDKMCPServer, method string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	response, err := server.HandleMessage(map[string]interface{}{"jsonrpc": "2.0", "id": 7, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	result, ok := response["result"].(map[string]interface{})
	if !ok || response["id"] != 7 {
		t.Fatalf("%s response = %v, want a result with id 7", method, response)
	}
	return result
}

func TestSDKMCPServer_Initialize(t *testing.T) {
	for requested, want := range map[string]string{
		"2025-06-18": "2025-06-18",
		"2099-01-01": defaultMCPProtocolVersion,
	} {
		result := mcpResult(t, protocolTestServer(t), "initialize", map[string]interface{}{"protocolVersion": requested})
		if result["protocolVersion"] != want {
			t.Errorf("requested %s: protocolVersion = %v, want %s", requested, result["protocolVersion"], want)
		}
		capabilities, _ := result["capabilities"].(map[string]interface{})
		if capabilities["tools"] == nil {
			t.Errorf("capabilities = %v, want tools", capabilities)
		}
		wantInfo := map[string]interface{}{"name": "srv", "version": "1.0.0"}
		if !reflect.DeepEqual(result["serverInfo"], wantInfo) {
			t.Errorf("serverInfo = %v, want %v", result["serverInfo"], wantInfo)
		}
	}
}

func TestSDKMCPServer_PingAndNotification(t *testing.T) {
	server := protocolTestServer(t)
	if result := mcpResult(t, server, "ping", nil); len(result) != 0 {
		t.Errorf("ping result = %v, want empty", result)
	}
	response, err := server.HandleMessage(map[string]interface{}{"method": "notifications/initialized"})
	if err != nil || response != nil {
		t.Errorf("notification = %v, %v; want no response", response, err)
	}
}

func TestSDKMCPServer_ListToolsWireNames(t *testing.T) {
	tools := mcpResult(t, protocolTestServer(t), "tools/list", nil)["tools"].([]map[string]interface{})
	tool := tools[0]
	schema := tool["inputSchema"].(map[string]interface{})
	if schema["type"] != "object" || schema["properties"].(map[string]interface{})["a"] == nil {
		t.Errorf("inputSchema = %v, want the type added and properties kept", schema)
	}
	if want := map[string]interface{}{"readOnlyHint": true}; !reflect.DeepEqual(tool["annotations"], want) {
		t.Errorf("annotations = %v, want %v", tool["annotations"], want)
	}
	if want := map[string]interface{}{"anthropic/maxResultSizeChars": 5000}; !reflect.DeepEqual(tool["_meta"], want) {
		t.Errorf("_meta = %v, want %v", tool["_meta"], want)
	}
}

func TestSDKMCPServer_HandlerErrorIsToolResult(t *testing.T) {
	result := mcpResult(t, protocolTestServer(t), "tools/call", map[string]interface{}{"name": "fail"})
	content := result["content"].([]map[string]interface{})
	if result["isError"] != true || content[0]["text"] != "boom" {
		t.Errorf("result = %v, want an error result saying boom", result)
	}
}

func TestMcpStatusResponse_WireShape(t *testing.T) {
	var status McpStatusResponse
	err := json.Unmarshal([]byte(`{"mcpServers":[{"name":"calc","status":"needs-auth","scope":"user",
		"serverInfo":{"name":"calculator","version":"1.0.0"},
		"tools":[{"name":"add","annotations":{"readOnly":true}}]}]}`), &status)
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Servers) != 1 {
		t.Fatalf("servers = %v, want 1", status.Servers)
	}
	s := status.Servers[0]
	if s.Status != McpConnectionNeedsAuth || s.ServerInfo == nil || s.ServerInfo.Version != "1.0.0" ||
		s.Scope == nil || *s.Scope != "user" || !*s.Tools[0].Annotations.ReadOnly {
		t.Errorf("server = %+v", s)
	}
}

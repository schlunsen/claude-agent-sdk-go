package transport

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/schlunsen/claude-agent-sdk-go/internal/log"
	"github.com/schlunsen/claude-agent-sdk-go/types"
)

type stubMCPServer struct{}

func (stubMCPServer) Name() string    { return "stub" }
func (stubMCPServer) Version() string { return "1" }
func (stubMCPServer) HandleMessage(map[string]interface{}) (map[string]interface{}, error) {
	return nil, nil
}

// mcpConfigFlag returns the MCP arguments buildCommandArgs produces.
func mcpConfigFlag(servers interface{}) []string {
	opts := types.NewClaudeAgentOptions().WithMcpServers(servers)
	args := NewSubprocessCLITransport("claude", "", nil, log.NewLogger(false), "", opts).buildCommandArgs()
	for i, arg := range args {
		if arg == "--mcp-config" {
			return args[i : i+2]
		}
		if strings.HasPrefix(arg, "--mcp-config=") {
			return args[i : i+1]
		}
	}
	return nil
}

func TestMcpConfigFromMap(t *testing.T) {
	http := types.McpHTTPServerConfig{Type: "http", URL: "http://x"}
	const httpJSON = `{"mcpServers":{"a":{"type":"http","url":"http://x"}}}`
	const sdkJSON = `{"mcpServers":{"a":{"type":"sdk","name":"stub"}}}`

	tests := []struct {
		name    string
		servers interface{}
		want    string
	}{
		{"struct config", map[string]interface{}{"a": http}, httpJSON},
		{"typed map", map[string]types.McpHTTPServerConfig{"a": http}, httpJSON},
		{"already wrapped", map[string]interface{}{"mcpServers": map[string]interface{}{"a": http}}, httpJSON},
		{"instance", map[string]interface{}{"a": stubMCPServer{}}, sdkJSON},
		{"typed instance map", map[string]types.MCPServer{"a": stubMCPServer{}}, sdkJSON},
		{"wrapped instance", map[string]interface{}{"mcpServers": map[string]interface{}{"a": stubMCPServer{}}}, sdkJSON},
		{"sdk config", map[string]interface{}{"a": types.McpSdkServerConfig{Type: "sdk", Name: "stub", Instance: stubMCPServer{}}}, sdkJSON},
		{"sdk config pointer", map[string]interface{}{"a": &types.McpSdkServerConfig{Type: "sdk", Name: "stub", Instance: stubMCPServer{}}}, sdkJSON},
		{"sdk config map", map[string]interface{}{"a": map[string]interface{}{"type": "sdk", "name": "stub", "instance": stubMCPServer{}}}, sdkJSON},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mcpConfigFlag(tt.servers)
			if len(got) != 2 {
				t.Fatalf("args = %q, want --mcp-config and a value", got)
			}
			var gotJSON, wantJSON interface{}
			if err := json.Unmarshal([]byte(got[1]), &gotJSON); err != nil {
				t.Fatalf("value %q is not JSON: %v", got[1], err)
			}
			if err := json.Unmarshal([]byte(tt.want), &wantJSON); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotJSON, wantJSON) {
				t.Errorf("config = %s, want %s", got[1], tt.want)
			}
		})
	}
}

func TestMcpConfigFromString(t *testing.T) {
	tests := []struct {
		servers interface{}
		want    []string
	}{
		{"/tmp/mcp.json", []string{"--mcp-config", "/tmp/mcp.json"}},
		{`{"mcpServers":{}}`, []string{"--mcp-config", `{"mcpServers":{}}`}},
		{"-odd.json", []string{"--mcp-config=-odd.json"}},
		{"", nil},
		{nil, nil},
		{map[string]interface{}{}, nil},
	}
	for _, tt := range tests {
		if got := mcpConfigFlag(tt.servers); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("McpServers %#v: args = %q, want %q", tt.servers, got, tt.want)
		}
	}
}

func TestSplitMcpServersNilInstance(t *testing.T) {
	var server *types.SDKMCPServer
	_, instances, ok := SplitMcpServers(map[string]interface{}{"a": server})
	if !ok || len(instances) != 0 {
		t.Errorf("instances = %v, ok = %v; want none and true", instances, ok)
	}
}

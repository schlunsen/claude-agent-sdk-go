package transport

import (
	"encoding/json"
	"reflect"
	"strings"

	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// mcpServersKey is the top-level key the CLI requires in --mcp-config JSON.
const mcpServersKey = "mcpServers"

// SplitMcpServers reads ClaudeAgentOptions.McpServers given as a map from
// server name to configuration, whatever the map's value type. It returns the
// configuration to send to the CLI, in which in-process servers appear as
// {"type":"sdk","name":...} without their instance, and those instances by
// name. A map that already nests its servers under "mcpServers" keeps its
// other top-level keys. ok is false if servers is not a map with string keys.
func SplitMcpServers(servers interface{}) (config map[string]interface{}, instances map[string]types.MCPServer, ok bool) {
	top, ok := stringMap(servers)
	if !ok {
		return nil, nil, false
	}

	config = map[string]interface{}{}
	byName := top
	if nested, isMap := stringMap(top[mcpServersKey]); isMap {
		byName = nested
		for key, value := range top {
			config[key] = value
		}
	}

	instances = map[string]types.MCPServer{}
	forCLI := make(map[string]interface{}, len(byName))
	for name, server := range byName {
		entry, instance := splitMcpServer(name, server)
		forCLI[name] = entry
		if instance != nil {
			instances[name] = instance
		}
	}
	config[mcpServersKey] = forCLI
	return config, instances, true
}

// splitMcpServer returns what the CLI is told about one server and, for an
// in-process server, its instance.
func splitMcpServer(key string, server interface{}) (entry interface{}, instance types.MCPServer) {
	sdkEntry := func(name string) map[string]interface{} {
		if name == "" {
			name = key
		}
		return map[string]interface{}{"type": "sdk", "name": name}
	}

	switch s := server.(type) {
	case types.McpSdkServerConfig:
		return sdkEntry(s.Name), asMCPServer(s.Instance)
	case *types.McpSdkServerConfig:
		if s == nil {
			return nil, nil
		}
		return sdkEntry(s.Name), asMCPServer(s.Instance)
	case map[string]interface{}:
		if s["type"] != "sdk" {
			return s, nil
		}
		name, _ := s["name"].(string)
		return sdkEntry(name), asMCPServer(s["instance"])
	}
	if instance := asMCPServer(server); instance != nil {
		return sdkEntry(instance.Name()), instance
	}
	return server, nil
}

// asMCPServer returns v as an in-process server, or nil if it is not one or is
// a nil pointer.
func asMCPServer(v interface{}) types.MCPServer {
	server, ok := v.(types.MCPServer)
	if !ok {
		return nil
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Ptr && rv.IsNil() {
		return nil
	}
	return server
}

// stringMap copies any map with string keys into a map[string]interface{}.
func stringMap(v interface{}) (map[string]interface{}, bool) {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	out := make(map[string]interface{}, rv.Len())
	for iter := rv.MapRange(); iter.Next(); {
		out[iter.Key().String()] = iter.Value().Interface()
	}
	return out, true
}

// mcpConfigArgs returns the --mcp-config arguments for
// ClaudeAgentOptions.McpServers, or nil if there is nothing to configure.
func mcpConfigArgs(servers interface{}) ([]string, error) {
	if servers == nil {
		return nil, nil
	}

	// A string is a file path or inline JSON, passed as is. One that begins
	// with "-" can only be a path; attaching it stops the CLI from reading it
	// as an option.
	if rv := reflect.ValueOf(servers); rv.Kind() == reflect.String {
		value := rv.String()
		switch {
		case value == "":
			return nil, nil
		case strings.HasPrefix(value, "-"):
			return []string{"--mcp-config=" + value}, nil
		default:
			return []string{"--mcp-config", value}, nil
		}
	}

	config := servers
	if byName, _, ok := SplitMcpServers(servers); ok {
		if named, _ := byName[mcpServersKey].(map[string]interface{}); len(named) == 0 {
			return nil, nil
		}
		config = byName
	}
	data, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	return []string{"--mcp-config", string(data)}, nil
}

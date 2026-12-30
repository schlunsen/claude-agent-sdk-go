package transport

import (
	"encoding/json"

	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// NormalizeSkills returns the Skills option with a list decoded from JSON as a
// []string. Anything else is returned as it is.
func NormalizeSkills(skills interface{}) interface{} {
	list, ok := skills.([]interface{})
	if !ok {
		return skills
	}
	names := make([]string, len(list))
	for i, entry := range list {
		name, ok := entry.(string)
		if !ok {
			return skills
		}
		names[i] = name
	}
	return names
}

// NormalizeSystemPrompt returns the SystemPrompt option with a preset or file
// prompt decoded from JSON as its type. Anything else is returned as it is.
func NormalizeSystemPrompt(prompt interface{}) interface{} {
	object, ok := prompt.(map[string]interface{})
	if !ok {
		return prompt
	}
	data, err := json.Marshal(object)
	if err != nil {
		return prompt
	}
	switch object["type"] {
	case "preset":
		var preset types.SystemPromptPreset
		if json.Unmarshal(data, &preset) == nil {
			return preset
		}
	case "file":
		var file types.SystemPromptFile
		if json.Unmarshal(data, &file) == nil && file.Path != "" {
			return file
		}
	}
	return prompt
}

// redactArgs returns args for logging, without the values that can hold
// secrets: inline settings and MCP server configuration.
func redactArgs(args []string) []string {
	redacted := append([]string(nil), args...)
	for i := 1; i < len(redacted); i++ {
		if args[i-1] == "--settings" || args[i-1] == "--mcp-config" {
			redacted[i] = "<redacted>"
		}
	}
	return redacted
}

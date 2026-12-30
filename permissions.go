package claude

import (
	"fmt"

	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// configureCanUseTool validates CanUseTool and routes permission prompts over
// stdio. Query and NewClient share it so both enforce the same rules. It
// returns a copy when it changes anything: writing to the caller's options
// would make a second use of them look like a conflicting configuration.
func configureCanUseTool(options *types.ClaudeAgentOptions) (*types.ClaudeAgentOptions, error) {
	if options.CanUseTool == nil {
		return options, nil
	}
	if options.PermissionPromptToolName != nil {
		return nil, fmt.Errorf("can_use_tool callback cannot be used with permission_prompt_tool_name")
	}
	configured := *options
	stdio := "stdio"
	configured.PermissionPromptToolName = &stdio
	return &configured, nil
}

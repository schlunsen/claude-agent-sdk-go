package internal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/schlunsen/claude-agent-sdk-go/internal/log"
	"github.com/schlunsen/claude-agent-sdk-go/internal/transport"
	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// Query manages bidirectional control message handling.
// It orchestrates message routing between the transport and application callbacks,
// handling permissions, hooks, and MCP message routing.
type Query struct {
	// Transport and lifecycle
	transport transport.Transport
	ctx       context.Context
	cancel    context.CancelFunc
	logger    *log.Logger

	// Request tracking
	mu                 sync.Mutex
	requestMap         map[string]chan responseResult
	inflight           map[string]context.CancelFunc // CLI requests being handled
	nextRequestID      int64
	hookCallbacks      map[string]types.HookCallbackFunc
	nextHookCallbackID int64

	// Callbacks
	canUseTool types.CanUseToolFunc
	hooks      map[types.HookEvent][]types.HookMatcher
	mcpServers map[string]types.MCPServer

	// Agent definitions (sent via initialize control protocol)
	agents map[string]types.AgentDefinition

	// excludeDynamicSections comes from a SystemPromptPreset and is sent via
	// initialize; nil leaves the CLI default.
	excludeDynamicSections *bool

	// skills is the explicit skill list sent via initialize; nil when Skills
	// is unset or "all", which need no filter.
	skills []string

	// Message handling
	messagesChan     chan types.Message
	messagesOnce     sync.Once // closes messagesChan exactly once
	stopChan         chan struct{}
	readLoopDone     chan struct{}
	started          bool
	initialized      bool                   // guarded by mu
	initializeResult map[string]interface{} // guarded by mu
	isStreamingMode  bool

	// lastErrorResult is an error result with nothing after it: the CLI then
	// exits non-zero on purpose. Only messageLoop uses it.
	lastErrorResult *types.ResultMessage
	// err is why the CLI's stream ended early; guarded by mu.
	err error

	// run tracks when the CLI is done with the run, so stdin can be closed.
	run *runTracker
}

// responseResult wraps the response or error from a control request.
type responseResult struct {
	response map[string]interface{}
	err      error
}

// normalizeSkills is transport.NormalizeSkills, named here because NewQuery has
// a parameter called transport.
var normalizeSkills = transport.NormalizeSkills

// NewQuery creates a new Query handler.
func NewQuery(ctx context.Context, transport transport.Transport, opts *types.ClaudeAgentOptions, logger *log.Logger, isStreamingMode bool) *Query {
	queryCtx, cancel := context.WithCancel(ctx)

	q := &Query{
		transport:       transport,
		ctx:             queryCtx,
		cancel:          cancel,
		logger:          logger,
		requestMap:      make(map[string]chan responseResult),
		inflight:        make(map[string]context.CancelFunc),
		hookCallbacks:   make(map[string]types.HookCallbackFunc),
		messagesChan:    make(chan types.Message, 100),
		stopChan:        make(chan struct{}),
		readLoopDone:    make(chan struct{}),
		isStreamingMode: isStreamingMode,
		mcpServers:      make(map[string]types.MCPServer),
	}

	var optionsEnv map[string]string
	if opts != nil {
		q.canUseTool = opts.CanUseTool
		q.hooks = opts.Hooks
		q.agents = opts.Agents
		q.excludeDynamicSections = presetExcludeDynamicSections(opts.SystemPrompt)
		if skills, ok := normalizeSkills(opts.Skills).([]string); ok {
			q.skills = append([]string{}, skills...) // non-nil: an empty list hides every skill
		}
		optionsEnv = opts.Env
	}
	q.run = newRunTracker(q.canUseTool != nil || len(q.hooks) > 0, RunEndCeiling(optionsEnv))
	q.registerSDKMCPServers(opts)

	return q
}

// presetExcludeDynamicSections returns the ExcludeDynamicSections flag of a
// SystemPromptPreset (by value or pointer), or nil for any other system prompt.
func presetExcludeDynamicSections(systemPrompt interface{}) *bool {
	switch sp := transport.NormalizeSystemPrompt(systemPrompt).(type) {
	case types.SystemPromptPreset:
		return sp.ExcludeDynamicSections
	case *types.SystemPromptPreset:
		if sp != nil {
			return sp.ExcludeDynamicSections
		}
	}
	return nil
}

// StampUserMessage applies ClaudeAgentOptions.VerbatimPrompts to an outgoing
// user message. When verbatim is true it sets "client_composed" to true
// (overwriting any caller-supplied value) so the CLI delivers the text as
// written, with no @path expansion and no slash-command dispatch. The message
// is modified in place and returned.
func StampUserMessage(msg map[string]interface{}, verbatim bool) map[string]interface{} {
	if verbatim {
		msg["client_composed"] = true
	}
	return msg
}

// initializeTimeoutEnv lengthens the initialize handshake timeout, in
// milliseconds, as in the Python SDK.
const initializeTimeoutEnv = "CLAUDE_CODE_STREAM_CLOSE_TIMEOUT"

// minInitializeTimeout is both the default and the shortest handshake timeout.
const minInitializeTimeout = 60 * time.Second

// initializeTimeout returns how long to wait for the initialize reply.
func initializeTimeout() time.Duration {
	ms, err := strconv.ParseInt(os.Getenv(initializeTimeoutEnv), 10, 32)
	if err != nil {
		return minInitializeTimeout
	}
	return max(time.Duration(ms)*time.Millisecond, minInitializeTimeout)
}

// Initialize sends initialization control request if in streaming mode.
func (q *Query) Initialize(ctx context.Context) (map[string]interface{}, error) {
	if !q.isStreamingMode {
		return nil, nil
	}

	q.mu.Lock()
	initialized, previous := q.initialized, q.initializeResult
	q.mu.Unlock()
	if initialized {
		return previous, nil
	}

	q.logger.Debug("Initializing control protocol...")

	// Build hooks configuration
	hooksConfig := make(map[string]interface{})
	if q.hooks != nil {
		for event, matchers := range q.hooks {
			if len(matchers) == 0 {
				continue
			}

			eventHooks := make([]map[string]interface{}, 0, len(matchers))
			for _, matcher := range matchers {
				callbackIDs := make([]string, 0, len(matcher.Hooks))
				for _, callback := range matcher.Hooks {
					callbackID := q.registerHookCallback(callback)
					callbackIDs = append(callbackIDs, callbackID)
				}

				hookConfig := map[string]interface{}{
					"hookCallbackIds": callbackIDs,
				}
				if matcher.Matcher != nil {
					hookConfig["matcher"] = *matcher.Matcher
				}
				if matcher.Timeout != nil {
					hookConfig["timeout"] = *matcher.Timeout
				}
				eventHooks = append(eventHooks, hookConfig)
			}
			hooksConfig[string(event)] = eventHooks
		}
	}

	// Send initialize request
	request := map[string]interface{}{
		"subtype": "initialize",
	}
	if len(hooksConfig) > 0 {
		request["hooks"] = hooksConfig
	}
	if q.excludeDynamicSections != nil {
		request["excludeDynamicSections"] = *q.excludeDynamicSections
	}
	if q.skills != nil {
		request["skills"] = q.skills
	}

	// Send agents via control protocol (matching Python/TypeScript SDK behavior)
	if len(q.agents) > 0 {
		agentsMap := make(map[string]interface{})
		for name, agent := range q.agents {
			agentDef := map[string]interface{}{
				"description": agent.Description,
				"prompt":      agent.Prompt,
			}
			if agent.Tools != nil { // an empty list means no tools, not all of them
				agentDef["tools"] = agent.Tools
			}
			if len(agent.Skills) > 0 {
				agentDef["skills"] = agent.Skills
			}
			if agent.Model != nil {
				agentDef["model"] = *agent.Model
			}
			if agent.Memory != nil {
				agentDef["memory"] = *agent.Memory
			}
			if len(agent.McpServers) > 0 {
				agentDef["mcpServers"] = agent.McpServers
			}
			if agent.MaxTurns != nil {
				agentDef["maxTurns"] = *agent.MaxTurns
			}
			if agent.InitialPrompt != nil {
				agentDef["initialPrompt"] = *agent.InitialPrompt
			}
			if agent.Background != nil {
				agentDef["background"] = *agent.Background
			}
			if agent.Effort != nil {
				agentDef["effort"] = string(*agent.Effort)
			}
			if agent.PermissionMode != nil {
				agentDef["permissionMode"] = string(*agent.PermissionMode)
			}
			agentsMap[name] = agentDef
		}
		request["agents"] = agentsMap
	}

	// Bound the handshake: MCP servers may take time to start, but a CLI that
	// never answers must not hang a caller whose context has no deadline.
	timeout := initializeTimeout()
	initCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	result, err := q.sendControlRequest(initCtx, request)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf("the CLI did not answer the initialize request within %s: %w", timeout, err)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			// Cancelled by the caller while connecting; Client.Connect reports it.
			q.logger.Debug("Control protocol initialization cancelled")
		} else {
			q.logger.Error("Control protocol initialization failed: %v", err)
		}
		return nil, types.NewControlProtocolErrorWithCause("initialization failed", err)
	}

	q.mu.Lock()
	q.initialized = true
	q.initializeResult = result
	q.mu.Unlock()
	q.logger.Debug("Control protocol initialized successfully")
	return result, nil
}

// Start begins the control message handling loop.
func (q *Query) Start(ctx context.Context) error {
	q.mu.Lock()
	if q.started {
		q.mu.Unlock()
		return types.NewControlProtocolError("query already started")
	}
	q.started = true
	q.mu.Unlock()

	// Start message reading loop
	go q.messageLoop()

	return nil
}

// Stop gracefully stops the query handler.
func (q *Query) Stop(ctx context.Context) error {
	// Signal stop
	select {
	case <-q.stopChan:
		// Already stopped
		return nil
	default:
		close(q.stopChan)
	}

	// Cancel context to stop all operations
	q.cancel()

	// Wait for read loop to complete
	select {
	case <-q.readLoopDone:
	case <-ctx.Done():
		return ctx.Err()
	}

	// messageLoop closed the channel on its way out, so this is normally a no-op.
	q.closeMessages()

	return nil
}

// GetMessages returns a channel for consuming normal (non-control) messages.
func (q *Query) GetMessages(ctx context.Context) <-chan types.Message {
	return q.messagesChan
}

// closeMessages closes the consumer channel exactly once.
func (q *Query) closeMessages() {
	q.messagesOnce.Do(func() { close(q.messagesChan) })
}

// messageLoop reads messages from transport and routes them.
func (q *Query) messageLoop() {
	defer close(q.readLoopDone)
	// Close the consumer channel however the loop ends, including when the CLI
	// exits on its own. Only Stop used to close it, so after a CLI crash
	// ReceiveResponse blocked forever and a consumer had no way to notice the
	// CLI was gone. routeMessage, the channel's only sender, runs on this
	// goroutine, so nothing can send after the close.
	defer q.closeMessages()
	// Nothing can wait on the run once the reader is gone.
	defer q.run.finish()

	messages := q.transport.ReadMessages(q.ctx)
	q.logger.Debug("Message routing loop started")

	for {
		select {
		case <-q.ctx.Done():
			q.logger.Debug("Message loop stopped: context cancelled")
			return
		case <-q.stopChan:
			q.logger.Debug("Message loop stopped: stop signal received")
			return
		case msg, ok := <-messages:
			if !ok {
				q.logger.Debug("Message loop stopped: transport channel closed")
				// Channel closed - transport has stopped
				q.recordStreamEnd()
				return
			}

			// Route message based on type
			if err := q.routeMessage(msg); err != nil {
				q.logger.Warning("Message routing error: %v", err)
				// Log error but continue processing
				// In a production system, we might want to report this via an error channel
				continue
			}
		}
	}
}

// recordStreamEnd stores the error behind a CLI that failed. An exit right
// after an error result becomes a ResultError, which says what went wrong.
func (q *Query) recordStreamEnd() {
	source, ok := q.transport.(interface{ ExitError() error })
	if !ok {
		return
	}
	err := source.ExitError()
	if err == nil {
		return
	}
	if q.lastErrorResult != nil && types.IsProcessError(err) {
		err = &types.ResultError{Result: q.lastErrorResult, Cause: err}
	}
	q.mu.Lock()
	q.err = err
	q.mu.Unlock()
}

// Err returns why the CLI failed, once the messages channel has closed. It is
// nil after a clean end, or one the caller caused.
func (q *Query) Err() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.err
}

// trackErrorResult remembers an error result until the conversation moves on;
// a failure after that is a new one.
func (q *Query) trackErrorResult(msg types.Message) {
	switch m := msg.(type) {
	case *types.ResultMessage:
		q.lastErrorResult = nil
		if m.IsError {
			q.lastErrorResult = m
		}
	case *types.SystemMessage:
		if m.Subtype != "session_state_changed" {
			q.lastErrorResult = nil
		}
	default:
		q.lastErrorResult = nil
	}
}

// routeMessage routes a message to the appropriate handler.
func (q *Query) routeMessage(msg types.Message) error {
	// Check message type
	msgType := msg.GetMessageType()
	q.logger.Debug("Routing message: type=%s", msgType)

	// Handle control responses
	if msgType == "control_response" {
		if sysMsg, ok := msg.(*types.SystemMessage); ok {
			return q.handleControlResponse(sysMsg)
		}
		return types.NewControlProtocolError("invalid control_response message type")
	}

	// Handle control requests
	if msgType == "control_request" {
		q.logger.Debug("Handling control request from CLI")
		if sysMsg, ok := msg.(*types.SystemMessage); ok {
			// Registered here, not in the goroutine, so a cancellation that
			// follows at once finds it.
			ctx, cancel := context.WithCancel(q.ctx)
			if sysMsg.RequestID != "" {
				q.mu.Lock()
				q.inflight[sysMsg.RequestID] = cancel
				q.mu.Unlock()
			}
			go func() {
				defer cancel()
				q.handleControlRequest(ctx, sysMsg)
			}()
			return nil
		}
		return types.NewControlProtocolError("invalid control_request message type")
	}

	// The CLI gave up on a request: stop its callback, and send no reply
	if msgType == "control_cancel_request" {
		if sysMsg, ok := msg.(*types.SystemMessage); ok {
			if cancel := q.takeInflight(sysMsg.RequestID); cancel != nil {
				cancel()
			}
		}
		return nil
	}
	if msgType == "keep_alive" {
		return nil
	}

	// Regular message - track the run, then send to consumer
	q.trackErrorResult(msg)
	if q.run.observe(msg) {
		return nil
	}
	select {
	case q.messagesChan <- msg:
		return nil
	case <-q.ctx.Done():
		return q.ctx.Err()
	}
}

// takeInflight removes a CLI request from the ones being handled and returns
// its cancel function, or nil if it was finished or cancelled already.
func (q *Query) takeInflight(requestID string) context.CancelFunc {
	q.mu.Lock()
	defer q.mu.Unlock()
	cancel := q.inflight[requestID]
	delete(q.inflight, requestID)
	return cancel
}

// handleControlResponse handles a control response message.
func (q *Query) handleControlResponse(msg *types.SystemMessage) error {
	// Parse response - use msg.Response for control_response messages
	responseData := msg.Response
	if responseData == nil {
		return types.NewControlProtocolError("invalid control response format: response field is nil")
	}

	requestID, ok := responseData["request_id"].(string)
	if !ok {
		return types.NewControlProtocolError("missing request_id in control response")
	}

	// Find pending request
	q.mu.Lock()
	responseChan, exists := q.requestMap[requestID]
	if exists {
		delete(q.requestMap, requestID)
	}
	q.mu.Unlock()

	if !exists {
		// Orphaned response - might be a timeout or duplicate
		return nil
	}

	// Check for error response
	subtype, _ := responseData["subtype"].(string)
	if subtype == "error" {
		errMsg, _ := responseData["error"].(string)
		if errMsg == "" {
			errMsg = "unknown control protocol error"
		}
		select {
		case responseChan <- responseResult{err: types.NewControlProtocolError(errMsg)}:
		case <-q.ctx.Done():
		}
		return nil
	}

	// Success response
	response, _ := responseData["response"].(map[string]interface{})
	select {
	case responseChan <- responseResult{response: response}:
	case <-q.ctx.Done():
	}

	return nil
}

// handleControlRequest handles an incoming control request from CLI. ctx ends
// when the CLI cancels the request.
func (q *Query) handleControlRequest(ctx context.Context, msg *types.SystemMessage) {
	q.logger.Debug("handleControlRequest: entered, msg.RequestID='%s', msg.Request=%+v", msg.RequestID, msg.Request)

	// Get request ID from top-level field (CLI sends it here)
	requestID := msg.RequestID

	// Get request data from Request field
	requestData := msg.Request

	q.logger.Debug("handleControlRequest: requestID='%s', requestData=%+v", requestID, requestData)

	// For CLI-initiated requests (like can_use_tool), there might not be a request_id
	// Generate one if needed
	if requestID == "" {
		requestID = fmt.Sprintf("cli-request-%d", atomic.AddInt64(&q.nextRequestID, 1))
		q.logger.Debug("handleControlRequest: generated requestID=%s for CLI-initiated request", requestID)
	}

	if requestData == nil {
		q.logger.Error("handleControlRequest: invalid control request format: requestData is nil")
		q.sendErrorResponse(requestID, "invalid control request format")
		return
	}

	subtype, _ := requestData["subtype"].(string)
	q.logger.Debug("handleControlRequest: subtype=%s", subtype)

	var response map[string]interface{}
	var err error

	switch subtype {
	case "can_use_tool":
		response, err = q.handlePermissionRequest(ctx, requestData)
	case "hook_callback":
		response, err = q.handleHookCallback(ctx, requestData)
	case "mcp_message":
		response, err = q.handleMCPMessage(ctx, requestData)
	case "interrupt":
		// Handle interrupt - just acknowledge for now
		response = make(map[string]interface{})
	case "set_permission_mode":
		// Handle permission mode change - acknowledge for now
		response = make(map[string]interface{})
	default:
		err = types.NewControlProtocolError("unsupported control request subtype: " + subtype)
	}

	if msg.RequestID != "" && q.takeInflight(msg.RequestID) == nil && ctx.Err() != nil {
		return // cancelled: the CLI no longer waits for a reply
	}

	if err != nil {
		q.sendErrorResponse(requestID, err.Error())
		return
	}

	q.sendSuccessResponse(requestID, response)
}

// handlePermissionRequest handles a permission request for tool use.
func (q *Query) handlePermissionRequest(ctx context.Context, requestData map[string]interface{}) (map[string]interface{}, error) {
	q.logger.Debug("handlePermissionRequest: entered, requestData=%+v", requestData)

	if q.canUseTool == nil {
		q.logger.Error("handlePermissionRequest: canUseTool callback is nil!")
		return nil, types.NewControlProtocolError("canUseTool callback is not provided")
	}

	q.logger.Debug("handlePermissionRequest: canUseTool callback is set")

	toolName, _ := requestData["tool_name"].(string)
	input, _ := requestData["input"].(map[string]interface{})
	suggestions, _ := requestData["permission_suggestions"].([]interface{})

	q.logger.Debug("handlePermissionRequest: toolName=%s, input=%+v", toolName, input)

	if toolName == "" || input == nil {
		q.logger.Error("handlePermissionRequest: missing tool_name or input")
		return nil, types.NewControlProtocolError("missing tool_name or input in permission request")
	}

	// Build permission context
	permissionUpdates := make([]types.PermissionUpdate, 0)
	for _, s := range suggestions {
		if suggestionMap, ok := s.(map[string]interface{}); ok {
			// Parse suggestion into PermissionUpdate
			// This is a simplified version - production code should handle all fields
			suggestionJSON, _ := json.Marshal(suggestionMap)
			var update types.PermissionUpdate
			if err := json.Unmarshal(suggestionJSON, &update); err == nil {
				permissionUpdates = append(permissionUpdates, update)
			}
		}
	}

	permissionCtx := types.ToolPermissionContext{
		Suggestions: permissionUpdates,
	}

	// Call permission callback
	q.logger.Debug("handlePermissionRequest: CALLING canUseTool callback for tool=%s", toolName)
	result, err := q.canUseTool(ctx, toolName, input, permissionCtx)
	q.logger.Debug("handlePermissionRequest: canUseTool callback returned: result=%+v, err=%v", result, err)
	if err != nil {
		q.logger.Error("handlePermissionRequest: canUseTool callback returned error: %v", err)
		return nil, err
	}

	// Convert result to response format
	response := make(map[string]interface{})

	// Accept results by value or by pointer
	switch r := result.(type) {
	case *types.PermissionResultAllow:
		if r != nil {
			result = *r
		}
	case *types.PermissionResultDeny:
		if r != nil {
			result = *r
		}
	}

	switch r := result.(type) {
	case types.PermissionResultAllow:
		response["behavior"] = "allow"
		if r.UpdatedInput != nil {
			response["updatedInput"] = *r.UpdatedInput
		} else {
			response["updatedInput"] = input
		}
		if len(r.UpdatedPermissions) > 0 {
			// The CLI ignores every update if one has no destination.
			updates := append([]types.PermissionUpdate(nil), r.UpdatedPermissions...)
			for i := range updates {
				if updates[i].Destination == nil || *updates[i].Destination == "" {
					session := types.DestinationSession
					updates[i].Destination = &session
				}
			}
			response["updatedPermissions"] = updates
		}

	case types.PermissionResultDeny:
		response["behavior"] = "deny"
		// The CLI can put this message in an error tool result, and the API
		// refuses one with empty content.
		message := r.Message
		if strings.TrimSpace(message) == "" {
			message = fmt.Sprintf("Permission to use %s has been denied.", toolName)
		}
		response["message"] = message
		if r.Interrupt {
			response["interrupt"] = r.Interrupt
		}

	default:
		return nil, types.NewControlProtocolError("permission callback returned invalid type")
	}

	return response, nil
}

// handleHookCallback handles a hook callback request.
func (q *Query) handleHookCallback(ctx context.Context, requestData map[string]interface{}) (map[string]interface{}, error) {
	callbackID, _ := requestData["callback_id"].(string)
	input := requestData["input"]
	var toolUseID *string
	if id, ok := requestData["tool_use_id"].(string); ok {
		toolUseID = &id
	}

	if callbackID == "" {
		return nil, types.NewControlProtocolError("missing callback_id in hook callback request")
	}

	// Find callback
	q.mu.Lock()
	callback, exists := q.hookCallbacks[callbackID]
	q.mu.Unlock()

	if !exists {
		return nil, types.NewControlProtocolError("no hook callback found for ID: " + callbackID)
	}

	// Build hook context
	hookCtx := types.HookContext{}

	// Call hook callback
	hookOutput, err := callback(ctx, input, toolUseID, hookCtx)
	if err != nil {
		return nil, err
	}

	return hookOutputToWire(hookOutput)
}

// hookOutputToWire converts what a hook callback returned to the JSON object
// the CLI expects. Callbacks may return a map, a SyncHookJSONOutput or an
// AsyncHookJSONOutput, the latter two by value or pointer.
//
// nil is an error, as None is in the Python SDK: the CLI counts it as a failed
// hook that made no decision, so a forgotten return is not mistaken for a
// verdict. A callback with no opinion returns an empty map.
func hookOutputToWire(output interface{}) (map[string]interface{}, error) {
	switch o := output.(type) {
	case map[string]interface{}:
		if o == nil {
			return map[string]interface{}{}, nil
		}
		return o, nil
	case *types.SyncHookJSONOutput:
		if o == nil {
			output = nil
		}
	case *types.AsyncHookJSONOutput:
		if o == nil {
			output = nil
		}
	case types.SyncHookJSONOutput, types.AsyncHookJSONOutput, nil:
	default:
		return nil, types.NewControlProtocolError(fmt.Sprintf(
			"hook callback returned %T: want map[string]interface{}, SyncHookJSONOutput or AsyncHookJSONOutput", output))
	}
	if output == nil {
		return nil, types.NewControlProtocolError("hook callback returned nil: return an empty map to make no decision")
	}

	data, err := json.Marshal(output)
	if err != nil {
		return nil, types.NewControlProtocolErrorWithCause("failed to marshal hook output", err)
	}
	var wire map[string]interface{}
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, types.NewControlProtocolErrorWithCause("failed to convert hook output", err)
	}
	return wire, nil
}

// handleMCPMessage handles an MCP message request.
func (q *Query) handleMCPMessage(ctx context.Context, requestData map[string]interface{}) (map[string]interface{}, error) {
	serverName, _ := requestData["server_name"].(string)
	message, _ := requestData["message"].(map[string]interface{})

	if serverName == "" || message == nil {
		return nil, types.NewControlProtocolError("missing server_name or message in MCP request")
	}

	// Find MCP server
	q.mu.Lock()
	server, exists := q.mcpServers[serverName]
	q.mu.Unlock()

	if !exists {
		// Return JSONRPC error response
		messageID := message["id"]
		return map[string]interface{}{
			"mcp_response": map[string]interface{}{
				"jsonrpc": "2.0",
				"id":      messageID,
				"error": map[string]interface{}{
					"code":    -32601,
					"message": fmt.Sprintf("Server '%s' not found", serverName),
				},
			},
		}, nil
	}

	// Route message to MCP server
	mcpResponse, err := callMCPServer(ctx, server, message)
	if err != nil {
		// Return JSONRPC error response
		messageID := message["id"]
		return map[string]interface{}{
			"mcp_response": map[string]interface{}{
				"jsonrpc": "2.0",
				"id":      messageID,
				"error": map[string]interface{}{
					"code":    -32603,
					"message": err.Error(),
				},
			},
		}, nil
	}

	return map[string]interface{}{
		"mcp_response": mcpResponse,
	}, nil
}

// sendControlRequest sends a control request to CLI and waits for response.
func (q *Query) sendControlRequest(ctx context.Context, request map[string]interface{}) (map[string]interface{}, error) {
	if !q.isStreamingMode {
		return nil, types.NewControlProtocolError("control requests require streaming mode")
	}

	// Generate unique request ID
	requestID := q.generateRequestID()

	// Create response channel
	responseChan := make(chan responseResult, 1)
	q.mu.Lock()
	q.requestMap[requestID] = responseChan
	q.mu.Unlock()

	// Build control request
	controlRequest := map[string]interface{}{
		"type":       "control_request",
		"request_id": requestID,
		"request":    request,
	}

	// Marshal and send
	data, err := json.Marshal(controlRequest)
	if err != nil {
		q.mu.Lock()
		delete(q.requestMap, requestID)
		q.mu.Unlock()
		return nil, types.NewControlProtocolErrorWithCause("failed to marshal control request", err)
	}

	if err := q.transport.Write(ctx, string(data)); err != nil {
		q.mu.Lock()
		delete(q.requestMap, requestID)
		q.mu.Unlock()
		// The write usually fails because the CLI just exited, and why it
		// exited says more than a broken pipe.
		select {
		case <-q.readLoopDone:
			if cause := q.Err(); cause != nil {
				err = cause
			}
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
		return nil, types.NewControlProtocolErrorWithCause("failed to send control request", err)
	}

	// Wait for response with timeout
	select {
	case result := <-responseChan:
		if result.err != nil {
			return nil, result.err
		}
		return result.response, nil
	case <-q.readLoopDone:
		// The CLI is gone, so no reply can come. One may have been delivered
		// just before the loop ended.
		select {
		case result := <-responseChan:
			return result.response, result.err
		default:
		}
		q.mu.Lock()
		delete(q.requestMap, requestID)
		q.mu.Unlock()
		if err := q.Err(); err != nil {
			return nil, err
		}
		return nil, types.NewCLIConnectionError("the CLI stopped before answering the control request")
	case <-ctx.Done():
		q.mu.Lock()
		delete(q.requestMap, requestID)
		q.mu.Unlock()
		return nil, ctx.Err()
	}
}

// sendSuccessResponse sends a success control response.
func (q *Query) sendSuccessResponse(requestID string, response map[string]interface{}) {
	controlResponse := map[string]interface{}{
		"type": "control_response",
		"response": map[string]interface{}{
			"subtype":    "success",
			"request_id": requestID,
			"response":   response,
		},
	}

	data, err := json.Marshal(controlResponse)
	if err != nil {
		q.logger.Error("sendSuccessResponse: failed to marshal response: %v", err)
		return
	}

	q.logger.Debug("sendSuccessResponse: sending control_response: %s", string(data))
	if err := q.transport.Write(q.ctx, string(data)); err != nil {
		q.logger.Error("sendSuccessResponse: failed to write: %v", err)
	}
}

// sendErrorResponse sends an error control response.
func (q *Query) sendErrorResponse(requestID string, errorMsg string) {
	controlResponse := map[string]interface{}{
		"type": "control_response",
		"response": map[string]interface{}{
			"subtype":    "error",
			"request_id": requestID,
			"error":      errorMsg,
		},
	}

	data, err := json.Marshal(controlResponse)
	if err != nil {
		return
	}

	_ = q.transport.Write(q.ctx, string(data))
}

// generateRequestID generates a unique request ID.
func (q *Query) generateRequestID() string {
	id := atomic.AddInt64(&q.nextRequestID, 1)
	return fmt.Sprintf("req_%d", id)
}

// registerHookCallback registers a hook callback and returns its ID.
func (q *Query) registerHookCallback(callback types.HookCallbackFunc) string {
	q.mu.Lock()
	defer q.mu.Unlock()

	id := atomic.AddInt64(&q.nextHookCallbackID, 1)
	callbackID := fmt.Sprintf("hook_%d", id)
	q.hookCallbacks[callbackID] = callback
	return callbackID
}

// SetModel changes the AI model during a conversation.
func (q *Query) SetModel(ctx context.Context, model string) error {
	request := map[string]interface{}{
		"subtype": "set_model",
		"model":   model,
	}
	_, err := q.sendControlRequest(ctx, request)
	return err
}

// Interrupt sends an interrupt signal to stop current processing.
func (q *Query) Interrupt(ctx context.Context) error {
	request := map[string]interface{}{
		"subtype": "interrupt",
	}
	_, err := q.sendControlRequest(ctx, request)
	return err
}

// SetPermissionMode changes the permission mode during a conversation.
func (q *Query) SetPermissionMode(ctx context.Context, mode types.PermissionMode) error {
	request := map[string]interface{}{
		"subtype": "set_permission_mode",
		"mode":    string(mode),
	}
	_, err := q.sendControlRequest(ctx, request)
	return err
}

// StopTask stops a running task by its ID.
func (q *Query) StopTask(ctx context.Context, taskID string) error {
	request := map[string]interface{}{
		"subtype": "stop_task",
		"task_id": taskID,
	}
	_, err := q.sendControlRequest(ctx, request)
	return err
}

// RewindFiles rewinds tracked files to the state at a specific user message.
func (q *Query) RewindFiles(ctx context.Context, userMessageID string) error {
	request := map[string]interface{}{
		"subtype":         "rewind_files",
		"user_message_id": userMessageID,
	}
	_, err := q.sendControlRequest(ctx, request)
	return err
}

// ReconnectMcpServer reconnects a disconnected or failed MCP server.
func (q *Query) ReconnectMcpServer(ctx context.Context, serverName string) error {
	request := map[string]interface{}{
		"subtype":    "mcp_reconnect",
		"serverName": serverName,
	}
	_, err := q.sendControlRequest(ctx, request)
	return err
}

// ToggleMcpServer enables or disables an MCP server at runtime.
func (q *Query) ToggleMcpServer(ctx context.Context, serverName string, enabled bool) error {
	request := map[string]interface{}{
		"subtype":    "mcp_toggle",
		"serverName": serverName,
		"enabled":    enabled,
	}
	_, err := q.sendControlRequest(ctx, request)
	return err
}

// GetMcpStatus queries the current MCP server connection status.
func (q *Query) GetMcpStatus(ctx context.Context) (map[string]interface{}, error) {
	request := map[string]interface{}{
		"subtype": "mcp_status",
	}
	return q.sendControlRequest(ctx, request)
}

// GetServerInfo returns the server information the CLI sent in its initialize
// response, such as the available commands and output styles. It makes no
// request; ctx is unused.
func (q *Query) GetServerInfo(_ context.Context) (map[string]interface{}, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.initialized {
		return nil, types.NewControlProtocolError("server info is not available: control protocol not initialized")
	}
	return maps.Clone(q.initializeResult), nil
}

// GetContextUsage queries the current context window usage by category.
//
// Returns the same data shown by the `/context` command in the CLI,
// including token counts per category, total usage, and detailed
// breakdowns of MCP tools, memory files, and agents.
//
// Example:
//
//	usage, err := client.GetContextUsage(ctx)
//	if err != nil {
//	    log.Fatal(err)
//	}
//	fmt.Printf("Using %.1f%% of context\n", usage.Percentage)
//	for _, cat := range usage.Categories {
//	    fmt.Printf("  %s: %d tokens\n", cat.Name, cat.Tokens)
//	}
func (q *Query) GetContextUsage(ctx context.Context) (*types.ContextUsageResponse, error) {
	request := map[string]interface{}{
		"subtype": "get_context_usage",
	}
	result, err := q.sendControlRequest(ctx, request)
	if err != nil {
		return nil, err
	}

	// Marshal the result back to JSON for proper unmarshaling
	data, err := json.Marshal(result)
	if err != nil {
		return nil, types.NewControlProtocolErrorWithCause("failed to marshal context usage response", err)
	}

	var usage types.ContextUsageResponse
	if err := json.Unmarshal(data, &usage); err != nil {
		return nil, types.NewControlProtocolErrorWithCause("failed to unmarshal context usage response", err)
	}

	return &usage, nil
}

// AddMCPServer adds an MCP server for handling MCP messages.
func (q *Query) AddMCPServer(name string, server types.MCPServer) {
	q.mu.Lock()
	q.mcpServers[name] = server
	q.mu.Unlock()

	// An SDK MCP server answers the CLI over stdin.
	q.run.mu.Lock()
	q.run.bidirectional = true
	q.run.mu.Unlock()
}

// matchesToolName checks if a tool name matches a matcher pattern.
// nolint:unused
func matchesToolName(toolName string, pattern *string) bool {
	if pattern == nil || *pattern == "" {
		return true // No pattern means match all
	}

	// Use regex for pattern matching
	regex, err := regexp.Compile(*pattern)
	if err != nil {
		return false
	}

	return regex.MatchString(toolName)
}

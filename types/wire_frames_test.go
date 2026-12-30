package types

import (
	"encoding/json"
	"testing"
)

// parseFrame decodes a CLI frame and asserts the message type it becomes.
func parseFrame[T Message](t *testing.T, frame string) T {
	t.Helper()
	msg, err := UnmarshalMessage([]byte(frame))
	if err != nil {
		t.Fatalf("UnmarshalMessage() failed: %v", err)
	}
	typed, ok := msg.(T)
	if !ok {
		t.Fatalf("got %T, want %T", msg, *new(T))
	}
	return typed
}

func wantStringPtr(t *testing.T, name string, got *string, want string) {
	t.Helper()
	if got == nil {
		t.Errorf("%s = nil, want %q", name, want)
	} else if *got != want {
		t.Errorf("%s = %q, want %q", name, *got, want)
	}
}

func TestResultModelUsage(t *testing.T) {
	for _, key := range []string{"modelUsage", "model_usage"} {
		t.Run(key, func(t *testing.T) {
			m := parseFrame[*ResultMessage](t, `{"type":"result","subtype":"success","duration_ms":10,"duration_api_ms":5,"is_error":false,"num_turns":1,"session_id":"s","`+key+`":{"claude-sonnet-5":{"inputTokens":12,"costUSD":0.5}}}`)
			usage, _ := m.ModelUsage["claude-sonnet-5"].(map[string]interface{})
			if usage["inputTokens"] != float64(12) {
				t.Errorf("ModelUsage = %v", m.ModelUsage)
			}

			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if again := parseFrame[*ResultMessage](t, string(data)); len(again.ModelUsage) != 1 {
				t.Errorf("ModelUsage lost in a round trip: %s", data)
			}
		})
	}
}

func TestResultMalformedOptionalField(t *testing.T) {
	m := parseFrame[*ResultMessage](t, `{"type":"result","subtype":"success","modelUsage":"none","permission_denials":7,"num_turns":3,"session_id":"s","result":"done"}`)
	if m.NumTurns != 3 || m.SessionID != "s" {
		t.Errorf("fields lost: %+v", m)
	}
	wantStringPtr(t, "Result", m.Result, "done")
}

const assistantFrame = `{"type":"assistant","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":4}},"parent_tool_use_id":null,"session_id":"s","uuid":"u"}`

func TestAssistantNestedMetadata(t *testing.T) {
	check := func(m *AssistantMessage) {
		t.Helper()
		wantStringPtr(t, "MessageID", m.MessageID, "msg_1")
		wantStringPtr(t, "StopReason", m.StopReason, "end_turn")
		wantStringPtr(t, "SessionID", m.SessionID, "s")
		if m.Usage["output_tokens"] != float64(4) {
			t.Errorf("Usage = %v", m.Usage)
		}
		if m.Model != "claude-sonnet-5" || len(m.Content) != 1 {
			t.Errorf("Model = %q, Content = %v", m.Model, m.Content)
		}
	}
	m := parseFrame[*AssistantMessage](t, assistantFrame)
	check(m)

	// The flat form this type marshals to reads back the same.
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	check(parseFrame[*AssistantMessage](t, string(data)))
}

func TestAssistantMalformedOptionalField(t *testing.T) {
	m := parseFrame[*AssistantMessage](t, `{"type":"assistant","message":{"id":7,"model":"m","content":[{"type":"text","text":"hi"}],"stop_reason":null,"usage":"n/a"},"uuid":9}`)
	if len(m.Content) != 1 || m.Model != "m" {
		t.Errorf("content or model lost: %+v", m)
	}
	if m.MessageID != nil || m.StopReason != nil || m.Usage != nil || m.UUID != nil {
		t.Errorf("malformed fields should stay unset: %+v", m)
	}
}

func TestAssistantMalformedContentFails(t *testing.T) {
	for _, frame := range []string{
		`{"type":"assistant","message":"text"}`,
		`{"type":"assistant","message":{"model":"m","content":"text"}}`,
		`{"type":"assistant","content":"text"}`,
	} {
		if _, err := UnmarshalMessage([]byte(frame)); err == nil {
			t.Errorf("no error for %s", frame)
		}
	}
}

func TestRateLimitEventFrame(t *testing.T) {
	m := parseFrame[*RateLimitEvent](t, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","resetsAt":1798700000,"rateLimitType":"five_hour","utilization":0.91,"overageStatus":"rejected","overageResetsAt":1798800000,"overageDisabledReason":"out_of_credits","isUsingOverage":false},"uuid":"u","session_id":"s"}`)
	check := func(info *RateLimitInfo) {
		t.Helper()
		if info.Status != RateLimitStatusAllowedWarning || info.RateLimitType != RateLimitTypeFiveHour {
			t.Errorf("Status = %q, RateLimitType = %q", info.Status, info.RateLimitType)
		}
		if info.ResetsAt == nil || *info.ResetsAt != 1798700000 {
			t.Errorf("ResetsAt = %v", info.ResetsAt)
		}
		if info.OverageResetsAt == nil || *info.OverageResetsAt != 1798800000 {
			t.Errorf("OverageResetsAt = %v", info.OverageResetsAt)
		}
		if info.Utilization == nil || *info.Utilization != 0.91 {
			t.Errorf("Utilization = %v", info.Utilization)
		}
		wantStringPtr(t, "OverageStatus", info.OverageStatus, "rejected")
		wantStringPtr(t, "OverageDisabledReason", info.OverageDisabledReason, "out_of_credits")
		if _, ok := info.Raw["isUsingOverage"]; !ok {
			t.Errorf("Raw = %v", info.Raw)
		}
	}
	check(m.RateLimitInfo)
	wantStringPtr(t, "UUID", m.UUID, "u")
	wantStringPtr(t, "SessionID", m.SessionID, "s")

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	check(parseFrame[*RateLimitEvent](t, string(data)).RateLimitInfo)
}

func TestRateLimitTolerance(t *testing.T) {
	old := parseFrame[*RateLimitEvent](t, `{"type":"rate_limit","rate_limit_info":{"status":"rejected","rate_limit_type":"seven_day","resets_at":123}}`)
	if old.RateLimitInfo.RateLimitType != RateLimitTypeSevenDay || old.RateLimitInfo.ResetsAt == nil {
		t.Errorf("snake_case form: %+v", old.RateLimitInfo)
	}

	bad := parseFrame[*RateLimitEvent](t, `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":"soon"}}`)
	if bad.RateLimitInfo.Status != RateLimitStatusRejected || bad.RateLimitInfo.ResetsAt != nil {
		t.Errorf("malformed resetsAt: %+v", bad.RateLimitInfo)
	}
	if bad.RateLimitInfo.Raw["resetsAt"] != "soon" {
		t.Errorf("Raw = %v", bad.RateLimitInfo.Raw)
	}

	for _, frame := range []string{
		`{"type":"rate_limit_event"}`,
		`{"type":"rate_limit_event","rate_limit_info":"x"}`,
	} {
		if m := parseFrame[*RateLimitEvent](t, frame); m.RateLimitInfo == nil {
			t.Errorf("RateLimitInfo is nil for %s", frame)
		}
	}
}

func TestHookEventFrames(t *testing.T) {
	m := parseFrame[*HookEventMessage](t, `{"type":"system","subtype":"hook_response","hook_id":"h","hook_name":"PreToolUse:Bash","hook_event":"PreToolUse","stdout":"ok","exit_code":0,"uuid":"u","session_id":"s"}`)
	if m.Type != "system" || m.Subtype != "hook_response" || m.Event != "PreToolUse" ||
		m.HookName != "PreToolUse:Bash" || m.UUID != "u" || m.SessionID != "s" {
		t.Errorf("got %+v", m)
	}
	if m.Data["stdout"] != "ok" || m.Data["exit_code"] != float64(0) {
		t.Errorf("Data = %v", m.Data)
	}

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	again := parseFrame[*HookEventMessage](t, string(data))
	if again.Event != "PreToolUse" || again.Data["stdout"] != "ok" {
		t.Errorf("round trip: got %+v", again)
	}

	fallback := parseFrame[*HookEventMessage](t, `{"type":"system","subtype":"hook_started","hook_event_name":"SessionStart","uuid":5}`)
	if fallback.Event != "SessionStart" || fallback.UUID != "" {
		t.Errorf("got %+v", fallback)
	}
}

// Consumers map tasks to agents with tool_use_id, so every task message has it.
func TestTaskStartedFields(t *testing.T) {
	m := parseFrame[*TaskStartedMessage](t, `{"type":"system","subtype":"task_started","task_id":"t1","description":"Look","task_type":"local_agent","tool_use_id":"toolu_1","uuid":"u","session_id":"s"}`)
	wantStringPtr(t, "ToolUseID", m.ToolUseID, "toolu_1")
	if m.Subtype != "task_started" || m.TaskID != "t1" || m.TaskType != "local_agent" || m.Description != "Look" || m.UUID != "u" {
		t.Errorf("got %+v", m)
	}
}

func TestTaskProgressFields(t *testing.T) {
	m := parseFrame[*TaskProgressMessage](t, `{"type":"system","subtype":"task_progress","task_id":"t1","description":"Look","tool_use_id":"toolu_1","last_tool_name":"Read","usage":{"total_tokens":9,"tool_uses":2,"duration_ms":30},"workflow_progress":[1],"uuid":"u","session_id":"s"}`)
	wantStringPtr(t, "ToolUseID", m.ToolUseID, "toolu_1")
	wantStringPtr(t, "LastToolName", m.LastToolName, "Read")
	if m.Usage == nil || *m.Usage != (TaskUsage{TotalTokens: 9, ToolUses: 2, DurationMs: 30}) {
		t.Errorf("Usage = %+v", m.Usage)
	}
	if m.Description != "Look" || m.UUID != "u" {
		t.Errorf("got %+v", m)
	}
	if m.Data["workflow_progress"] == nil || m.Data["task_id"] != "t1" {
		t.Errorf("Data should hold the full message, got %v", m.Data)
	}

	own := parseFrame[*TaskProgressMessage](t, `{"type":"task_progress","task_id":"t1","data":{"step":1}}`)
	if len(own.Data) != 1 || own.Data["step"] != float64(1) {
		t.Errorf("explicit data object: got %v", own.Data)
	}
}

func TestTaskNotificationFields(t *testing.T) {
	m := parseFrame[*TaskNotificationMessage](t, `{"type":"system","subtype":"task_notification","task_id":"t1","tool_use_id":"toolu_1","status":"completed","output_file":"/tmp/t1.output","summary":"Found it","usage":{"total_tokens":9},"uuid":"u","session_id":"s"}`)
	wantStringPtr(t, "ToolUseID", m.ToolUseID, "toolu_1")
	if m.Summary != "Found it" || m.OutputFile != "/tmp/t1.output" || m.Status != "completed" || m.UUID != "u" {
		t.Errorf("got %+v", m)
	}
	if m.Usage == nil || m.Usage.TotalTokens != 9 || m.Data["summary"] != "Found it" {
		t.Errorf("Usage = %+v, Data = %v", m.Usage, m.Data)
	}
}

func TestTaskMalformedOptionalFields(t *testing.T) {
	started := parseFrame[*TaskStartedMessage](t, `{"type":"system","subtype":"task_started","description":4,"task_id":"t1","task_type":"local_agent"}`)
	if started.TaskID != "t1" || started.TaskType != "local_agent" {
		t.Errorf("got %+v", started)
	}
	done := parseFrame[*TaskNotificationMessage](t, `{"type":"system","subtype":"task_notification","usage":"?","summary":[],"task_id":"t1","status":"failed"}`)
	if done.TaskID != "t1" || done.Status != "failed" {
		t.Errorf("got %+v", done)
	}
	updated := parseFrame[*TaskUpdatedMessage](t, `{"type":"system","subtype":"task_updated","patch":"?","task_id":"t1"}`)
	if updated.TaskID != "t1" {
		t.Errorf("got %+v", updated)
	}
}

func TestPermissionRequestHookOutputUsesDecision(t *testing.T) {
	data, err := json.Marshal(&PermissionRequestHookSpecificOutput{
		HookEventName: "PermissionRequest",
		Decision:      map[string]interface{}{"behavior": "allow"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}`; string(data) != want {
		t.Errorf("got %s, want %s", data, want)
	}
}

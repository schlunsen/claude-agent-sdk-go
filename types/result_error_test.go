package types

import (
	"encoding/json"
	"testing"
)

func TestResultError_Text(t *testing.T) {
	tests := map[string]struct{ result, want string }{
		"errors first":       {`{"subtype":"error_during_execution","errors":["a"," ","b"],"result":"r"}`, "a; b"},
		"bare string":        {`{"subtype":"x","errors":"a"}`, "a"},
		"API failure text":   {`{"subtype":"success","errors":[],"result":"API Error: overloaded"}`, "API Error: overloaded"},
		"subtype":            {`{"subtype":"error_max_turns"}`, "error_max_turns"},
		"status":             {`{"subtype":"success","api_error_status":529}`, "API error (HTTP 529)"},
		"nothing to go on":   {`{"subtype":"success","errors":null}`, "unknown error"},
		"odd errors ignored": {`{"subtype":"x","errors":{"a":1}}`, "x"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var result ResultMessage
			if err := json.Unmarshal([]byte(tt.result), &result); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			want := "Claude Code returned an error result: " + tt.want
			if got := (&ResultError{Result: &result}).Error(); got != want {
				t.Errorf("Error() = %q, want %q", got, want)
			}
		})
	}
}

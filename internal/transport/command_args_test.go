package transport

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/schlunsen/claude-agent-sdk-go/internal/log"
	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// argsFor builds the CLI arguments for opts, with the error Connect would return.
func argsFor(t *testing.T, opts *types.ClaudeAgentOptions) ([]string, error) {
	t.Helper()
	cwd := ""
	if opts.CWD != nil {
		cwd = *opts.CWD
	}
	tr := NewSubprocessCLITransport("claude", cwd, nil, log.NewLogger(false), "", opts)
	args := tr.buildCommandArgs()
	return args, tr.argsErr
}

// flagValues returns the values given to flag, one per occurrence.
func flagValues(args []string, flag string) []string {
	var values []string
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			values = append(values, args[i+1])
		}
	}
	return values
}

func hasFlag(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag || strings.HasPrefix(arg, flag+"=") {
			return true
		}
	}
	return false
}

// settingsFor returns the decoded --settings value, which must appear once.
func settingsFor(t *testing.T, opts *types.ClaudeAgentOptions) map[string]interface{} {
	t.Helper()
	args, err := argsFor(t, opts)
	if err != nil {
		t.Fatalf("argsErr: %v", err)
	}
	if hasFlag(args, "--sandbox") {
		t.Error("--sandbox is not a CLI flag and must not be sent")
	}
	values := flagValues(args, "--settings")
	if len(values) != 1 {
		t.Fatalf("--settings values = %q, want exactly one", values)
	}
	var settings map[string]interface{}
	if err := json.Unmarshal([]byte(values[0]), &settings); err != nil {
		t.Fatalf("--settings is not JSON: %v", err)
	}
	return settings
}

func assertJSON(t *testing.T, got interface{}, want string) {
	t.Helper()
	var wantValue interface{}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("bad want: %v", err)
	}
	if !reflect.DeepEqual(got, wantValue) {
		data, _ := json.Marshal(got)
		t.Errorf("got  %s\nwant %s", data, want)
	}
}

func boolPtr(b bool) *bool { return &b }

func TestSandboxTravelsInSettings(t *testing.T) {
	image := "ubuntu"
	settings := settingsFor(t, types.NewClaudeAgentOptions().WithSandbox(&types.SandboxSettings{
		Enabled: boolPtr(true),
		Image:   &image, //nolint:staticcheck // deprecated, must not be sent
		IgnoreViolations: types.SandboxIgnoreViolations{
			"*": {"/tmp/x"},
		},
	}))
	assertJSON(t, settings, `{"sandbox":{"enabled":true,"ignoreViolations":{"*":["/tmp/x"]}}}`)
}

func TestSandboxMergesOverInlineSettings(t *testing.T) {
	settings := settingsFor(t, types.NewClaudeAgentOptions().
		WithSettings(`{"model":"m","sandbox":{"enabled":false,"failIfUnavailable":true,"excludedCommands":["docker"],
			"network":{"allowedDomains":["a"],"deniedDomains":["x","y"],"httpProxyPort":8080,"allowLocalBinding":true}}}`).
		WithSandbox(&types.SandboxSettings{
			Enabled:          boolPtr(true),
			ExcludedCommands: []string{},
			Network: &types.SandboxNetworkConfig{
				AllowedDomains: []string{"b"},
				DeniedDomains:  []string{"y", "z"},
			},
		}))
	assertJSON(t, settings, `{"model":"m","sandbox":{"enabled":true,"failIfUnavailable":true,"excludedCommands":[],
		"network":{"allowedDomains":["b"],"deniedDomains":["x","y","z"],"allowLocalBinding":true}}}`)
}

// A file's folder-relative paths must keep pointing at the same place once its
// contents are sent inline.
func TestSandboxMergesOverSettingsFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix paths")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	content := "\ufeff" + `{"permissions":{"deny":["Read(/secret)","Read(//etc/x)","Bash(rm)"]},
		"sandbox":{"filesystem":{"denyRead":["keys","/abs","~/h"]}}}`
	if err := os.WriteFile(filepath.Join(dir, "s.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := settingsFor(t, types.NewClaudeAgentOptions().
		WithCWD(dir).
		WithSettings("s.json").
		WithSandbox(&types.SandboxSettings{Enabled: boolPtr(true)}))
	// The CLI protects a settings file only when it gets the path, so the SDK
	// adds the denyWrite entry and the ask rule itself.
	assertJSON(t, settings, `{"permissions":{"deny":["Read(/`+dir+`/secret)","Read(//etc/x)","Bash(rm)"],
			"ask":["Edit(/`+dir+`/s.json)"]},
		"sandbox":{"enabled":true,"filesystem":{"denyRead":["`+dir+`/keys","/abs","~/h"],"denyWrite":["`+dir+`/s.json"]}}}`)
}

// An ask rule would prompt even in bypassPermissions mode, so that mode only
// gets the sandbox entry.
func TestSettingsFileProtectionInBypassMode(t *testing.T) {
	file := filepath.Join(t.TempDir(), "s.json")
	bypass := string(types.PermissionModeBypassPermissions)
	for name, tc := range map[string]struct {
		content string
		opts    *types.ClaudeAgentOptions
	}{
		"option":        {`{}`, types.NewClaudeAgentOptions().WithPermissionMode(types.PermissionModeBypassPermissions)},
		"skip flag":     {`{}`, types.NewClaudeAgentOptions().WithAllowDangerouslySkipPermissions(true).WithDangerouslySkipPermissions(true)},
		"extra arg":     {`{}`, types.NewClaudeAgentOptions().WithExtraArg("permission-mode", &bypass)},
		"settings file": {`{"permissions":{"defaultMode":"bypassPermissions"}}`, types.NewClaudeAgentOptions()},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			settings := settingsFor(t, tc.opts.WithSettings(file).
				WithSandbox(&types.SandboxSettings{Enabled: boolPtr(true)}))
			permissions, _ := settings["permissions"].(map[string]interface{})
			if ask, ok := permissions["ask"]; ok {
				t.Errorf("ask = %v, want none", ask)
			}
			sandbox, _ := settings["sandbox"].(map[string]interface{})
			filesystem, _ := sandbox["filesystem"].(map[string]interface{})
			if deny, _ := filesystem["denyWrite"].([]interface{}); len(deny) != 1 {
				t.Errorf("denyWrite = %v, want the settings file", filesystem["denyWrite"])
			}
		})
	}
}

func TestSandboxUsesExtraArgSettings(t *testing.T) {
	extra := `{"model":"m"}`
	settings := settingsFor(t, types.NewClaudeAgentOptions().
		WithExtraArg("settings", &extra).
		WithSandbox(&types.SandboxSettings{Enabled: boolPtr(true)}))
	assertJSON(t, settings, `{"model":"m","sandbox":{"enabled":true}}`)
}

func TestSettingsWithoutSandboxPassThrough(t *testing.T) {
	args, err := argsFor(t, types.NewClaudeAgentOptions().WithSettings("no/such/file.json"))
	if err != nil {
		t.Fatalf("argsErr: %v", err)
	}
	if got := flagValues(args, "--settings"); len(got) != 1 || got[0] != "no/such/file.json" {
		t.Errorf("--settings = %q", got)
	}
}

// Connect must refuse to start a CLI that would run without what was asked for.
func TestConnectRejectsUnusableOptions(t *testing.T) {
	enabled := &types.SandboxSettings{Enabled: boolPtr(true)}
	for name, opts := range map[string]*types.ClaudeAgentOptions{
		"missing settings file": types.NewClaudeAgentOptions().WithSettings("/no/such/file.json").WithSandbox(enabled),
		"malformed settings":    types.NewClaudeAgentOptions().WithSettings(`{"a":}`).WithSandbox(enabled),
		"docker sandbox":        types.NewClaudeAgentOptions().WithSandbox(&types.SandboxSettings{Type: "docker"}), //nolint:staticcheck // deprecated, must be rejected
		"skill name":            types.NewClaudeAgentOptions().WithSkills([]string{"a),Bash(*"}),
		"skill string":          types.NewClaudeAgentOptions().WithSkills("pdf"),
	} {
		t.Run(name, func(t *testing.T) {
			tr := NewSubprocessCLITransport("/bin/echo", "", nil, log.NewLogger(false), "", opts)
			if err := tr.Connect(context.Background()); !types.IsCLIConnectionError(err) {
				_ = tr.Close(context.Background())
				t.Errorf("Connect = %v, want a CLIConnectionError", err)
			}
		})
	}
}

func TestSettingsErrorHidesInlineJSON(t *testing.T) {
	for _, settings := range []string{`{"env":{"TOKEN":"hunter2"}`, `{"TOKEN":"hunter2"`} {
		_, err := argsFor(t, types.NewClaudeAgentOptions().
			WithSettings(settings).
			WithSandbox(&types.SandboxSettings{Enabled: boolPtr(true)}))
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("err = %v, want an error without the settings text", err)
		}
	}
}

func TestSkillsAndSettingSources(t *testing.T) {
	for _, tt := range []struct {
		name        string
		opts        *types.ClaudeAgentOptions
		wantAllowed []string
		wantSources []string
	}{
		{"nothing set", types.NewClaudeAgentOptions(), nil, nil},
		{"all skills", types.NewClaudeAgentOptions().WithSkills("all"), []string{"Skill"}, []string{"user,project"}},
		{"listed skills", types.NewClaudeAgentOptions().WithAllowedTools("Read", "Skill(pdf)").WithSkills([]string{"pdf", "p:docx"}),
			[]string{"Read,Skill(pdf),Skill(p:docx)"}, []string{"user,project"}},
		{"no skills", types.NewClaudeAgentOptions().WithSkills([]string{}), nil, []string{"user,project"}},
		// Both spellings turn filesystem settings off, for example for an
		// untrusted folder whose settings can run hooks.
		{"no sources", types.NewClaudeAgentOptions().WithSettingSources(), nil, []string{""}},
		{"empty source", types.NewClaudeAgentOptions().WithSettingSources(types.SettingSource("")), nil, []string{""}},
		{"skills keep no sources", types.NewClaudeAgentOptions().WithSkills("all").WithSettingSources(), []string{"Skill"}, []string{""}},
		{"skills keep empty source", types.NewClaudeAgentOptions().WithSkills("all").WithSettingSources(types.SettingSource("")),
			[]string{"Skill"}, []string{""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args, err := argsFor(t, tt.opts)
			if err != nil {
				t.Fatalf("argsErr: %v", err)
			}
			if got := flagValues(args, "--allowedTools"); !reflect.DeepEqual(got, tt.wantAllowed) {
				t.Errorf("--allowedTools = %q, want %q", got, tt.wantAllowed)
			}
			if got := flagValues(args, "--setting-sources"); !reflect.DeepEqual(got, tt.wantSources) {
				t.Errorf("--setting-sources = %q, want %q", got, tt.wantSources)
			}
			if hasFlag(args, "--skills") {
				t.Error("--skills is not a CLI flag and must not be sent")
			}
		})
	}
}

func TestValidateSkillName(t *testing.T) {
	for _, name := range []string{"pdf", "plugin:docx", "my skill", "a*b"} {
		if err := validateSkillName(name); err != nil {
			t.Errorf("%q: unexpected error %v", name, err)
		}
	}
	for _, name := range []string{"", " ", " pdf", "a,b", "a(b", "a)b", "a\nb", "a\u0085b", "\ufeffa", "*", "p:*", "a *", "/pdf", `a\\b`, `a\`, "\xff"} {
		if err := validateSkillName(name); err == nil {
			t.Errorf("%q: expected an error", name)
		}
	}
}

func TestBudgetsAndExtraArgs(t *testing.T) {
	value, dashed := "v", "-v"
	opts := types.NewClaudeAgentOptions().
		WithMaxBudgetUSD(0.004).
		WithTaskBudget(&types.TaskBudget{MaxTokens: 5000}).
		WithExtraArg("flag", nil).
		WithExtraArg("pair", &value).
		WithExtraArg("zdash", &dashed)
	args, err := argsFor(t, opts)
	if err != nil {
		t.Fatalf("argsErr: %v", err)
	}
	if got := flagValues(args, "--max-budget-usd"); len(got) != 1 || got[0] != "0.004" {
		t.Errorf("--max-budget-usd = %q", got)
	}
	if got := flagValues(args, "--task-budget"); len(got) != 1 || got[0] != "5000" {
		t.Errorf("--task-budget = %q", got)
	}
	if got, want := args[len(args)-4:], []string{"--flag", "--pair", "v", "--zdash=-v"}; !reflect.DeepEqual(got, want) {
		t.Errorf("extra args = %q, want %q", got, want)
	}
}

func TestSystemPromptPointers(t *testing.T) {
	text := "more"
	for _, tt := range []struct {
		prompt interface{}
		flag   string
		want   string
	}{
		{&types.SystemPromptPreset{Type: "preset", Preset: "claude_code", Append: &text}, "--append-system-prompt", "more"},
		{&types.SystemPromptFile{Type: "file", Path: "/p.md"}, "--system-prompt-file", "/p.md"},
	} {
		args, err := argsFor(t, types.NewClaudeAgentOptions().WithSystemPrompt(tt.prompt))
		if err != nil {
			t.Fatalf("argsErr: %v", err)
		}
		if got := flagValues(args, tt.flag); len(got) != 1 || got[0] != tt.want {
			t.Errorf("%T: %s = %q, want %q", tt.prompt, tt.flag, got, tt.want)
		}
	}
}

func TestResumeCannotInjectAFlag(t *testing.T) {
	id := "--dangerously-skip-permissions"
	tr := NewSubprocessCLITransport("claude", "", nil, log.NewLogger(false), id, types.NewClaudeAgentOptions())
	args := tr.buildCommandArgs()
	if !contains(args, "--resume="+id) || contains(args, id) {
		t.Errorf("args = %q", args)
	}
}

func TestEmptySettingsFallBackToExtraArg(t *testing.T) {
	extra := `{"permissions":{"deny":["Bash"]}}`
	settings := settingsFor(t, types.NewClaudeAgentOptions().
		WithSettings("").
		WithExtraArg("settings", &extra).
		WithSandbox(&types.SandboxSettings{Enabled: boolPtr(true)}))
	assertJSON(t, settings, `{"permissions":{"deny":["Bash"]},"sandbox":{"enabled":true}}`)
}

func TestUnencodableMcpServersFail(t *testing.T) {
	opts := types.NewClaudeAgentOptions().WithMcpServers(map[string]interface{}{"x": make(chan int)})
	if _, err := argsFor(t, opts); err == nil {
		t.Error("no error for a server that cannot be encoded")
	}
}

// Options read from a JSON file hold generic lists and maps.
func TestOptionsDecodedFromJSON(t *testing.T) {
	var opts types.ClaudeAgentOptions
	if err := json.Unmarshal([]byte(`{"skills":["pdf"],"system_prompt":{"type":"preset","preset":"claude_code","append":"more"}}`), &opts); err != nil {
		t.Fatal(err)
	}
	args, err := argsFor(t, &opts)
	if err != nil {
		t.Fatalf("argsErr: %v", err)
	}
	if got := flagValues(args, "--allowedTools"); len(got) != 1 || got[0] != "Skill(pdf)" {
		t.Errorf("--allowedTools = %q", got)
	}
	if got := flagValues(args, "--append-system-prompt"); len(got) != 1 || got[0] != "more" {
		t.Errorf("--append-system-prompt = %q", got)
	}
}

func TestRedactArgs(t *testing.T) {
	args := []string{"--settings", "secret", "--mcp-config", "secret", "--model", "m"}
	got := strings.Join(redactArgs(args), " ")
	if strings.Contains(got, "secret") || !strings.Contains(got, "--model m") {
		t.Errorf("redacted = %q", got)
	}
	if args[1] != "secret" {
		t.Error("the caller's arguments were modified")
	}
}

package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// settingsExtraArg is the ExtraArgs key that names the CLI's --settings flag.
const settingsExtraArg = "settings"

// sandboxCombinedLists are the lists, by dotted path, that the sandbox option
// adds to instead of replacing. Every other list is replaced: combining an
// allow-list or excludedCommands would allow more than the option chose.
var sandboxCombinedLists = map[string]bool{
	"filesystem.denyRead":   true,
	"filesystem.denyWrite":  true,
	"network.deniedDomains": true,
	"credentials.files":     true,
	"credentials.envVars":   true,
}

// sandboxReplacedWhole are nested objects the option replaces as a unit, since
// mixing halves of two commands or two certificate pairs makes no sense.
var sandboxReplacedWhole = map[string]bool{
	"ripgrep":              true,
	"network.tlsTerminate": true,
}

// buildSettingsValue returns the value for --settings, or "" for none. The CLI
// has no sandbox flag: the sandbox option travels as the "sandbox" key of the
// settings, merged over any sandbox block the settings already have.
//
// Without a sandbox option, Settings is passed through untouched. With one,
// ExtraArgs["settings"] stands in for an unset or empty Settings, because the CLI reads
// only the last --settings flag and a second one would discard the sandbox.
//
// Settings that cannot be loaded are an error: starting without them would
// drop the caller's permission rules and hooks.
//
// Not ported from the Python SDK yet: the rules for a sandbox option with
// filesystem or credentials keys, which SandboxSettings does not have.
func (t *SubprocessCLITransport) buildSettingsValue() (string, error) {
	settings := ""
	if t.options.Settings != nil {
		settings = *t.options.Settings
	}
	sandbox := t.options.Sandbox
	if sandbox == nil {
		return settings, nil
	}
	if strings.TrimSpace(settings) == "" {
		if extra := t.options.ExtraArgs[settingsExtraArg]; extra != nil {
			settings = *extra
		}
	}

	option, err := t.sandboxOption(sandbox)
	if err != nil {
		return "", err
	}
	merged, file, err := loadSettings(settings, t.cwd)
	if err != nil {
		return "", err
	}
	base, _ := merged["sandbox"].(map[string]interface{})
	merged["sandbox"] = mergeSandboxSettings(base, option)
	if file != "" {
		t.protectSettingsFile(merged, file)
	}

	data, err := json.Marshal(merged)
	if err != nil {
		return "", types.NewCLIConnectionErrorWithCause("failed to encode settings", err)
	}
	return string(data), nil
}

// sandboxOption converts the sandbox option to its settings form.
func (t *SubprocessCLITransport) sandboxOption(sandbox *types.SandboxSettings) (map[string]interface{}, error) {
	//nolint:staticcheck // reads the deprecated fields to report them
	if sandbox.Type != "" || sandbox.Image != nil || len(sandbox.Volumes) > 0 || len(sandbox.Env) > 0 {
		if sandbox.Enabled == nil {
			// Dropping these fields would leave nothing that turns a sandbox
			// on, and the session would run without the one the caller wants.
			return nil, types.NewCLIConnectionError(
				"SandboxSettings.Type, Image, Volumes and Env are not supported by Claude Code: set Enabled to turn the sandbox on")
		}
		t.logger.Warning("Ignoring SandboxSettings.Type, Image, Volumes and Env: Claude Code does not support them")
	}
	data, err := json.Marshal(sandbox)
	if err != nil {
		return nil, types.NewCLIConnectionErrorWithCause("failed to encode sandbox settings", err)
	}
	option, err := decodeObject(data)
	if err != nil {
		return nil, types.NewCLIConnectionErrorWithCause("failed to encode sandbox settings", err)
	}
	return option, nil
}

// protectSettingsFile keeps sandboxed commands from writing the settings file
// and requires approval to edit it. The CLI does this itself only when it is
// given the file's path, and here it gets the contents.
func (t *SubprocessCLITransport) protectSettingsFile(settings map[string]interface{}, file string) {
	appendSetting(settings, file, "sandbox", "filesystem", "denyWrite")
	// An ask rule would also apply in bypassPermissions mode, where the CLI
	// does not require approval.
	if !t.startsInBypassMode(settings) {
		appendSetting(settings, "Edit("+rulePath(file)+")", "permissions", "ask")
	}
}

// startsInBypassMode reports whether the options or the settings start the
// session in bypassPermissions mode.
func (t *SubprocessCLITransport) startsInBypassMode(settings map[string]interface{}) bool {
	if t.options.AllowDangerouslySkipPermissions && t.options.DangerouslySkipPermissions {
		return true
	}
	if _, ok := t.options.ExtraArgs["dangerously-skip-permissions"]; ok {
		return true
	}
	mode := ""
	if extra := t.options.ExtraArgs["permission-mode"]; extra != nil {
		mode = *extra
	}
	if mode == "" && t.options.PermissionMode != nil {
		mode = string(*t.options.PermissionMode)
	}
	if mode == "" {
		permissions, _ := settings["permissions"].(map[string]interface{})
		mode, _ = permissions["defaultMode"].(string)
	}
	return mode == string(types.PermissionModeBypassPermissions)
}

// appendSetting adds entry to the list at a path of keys, creating what is
// missing or null. It adds nothing if a value on the path has another type,
// which the CLI reports itself.
func appendSetting(settings map[string]interface{}, entry string, path ...string) {
	node := settings
	last := len(path) - 1
	for _, key := range path[:last] {
		if node[key] == nil {
			node[key] = map[string]interface{}{}
		}
		child, ok := node[key].(map[string]interface{})
		if !ok {
			return
		}
		node = child
	}
	if node[path[last]] == nil {
		node[path[last]] = []interface{}{}
	}
	if list, ok := node[path[last]].([]interface{}); ok {
		node[path[last]] = append(list, entry)
	}
}

// loadSettings parses settings given as inline JSON or as a file path relative
// to cwd. Empty settings give an empty object. For a file it also returns the
// absolute path, with symlinks resolved.
func loadSettings(settings, cwd string) (map[string]interface{}, string, error) {
	settings = strings.TrimSpace(settings)
	if settings == "" {
		return map[string]interface{}{}, "", nil
	}
	if strings.HasPrefix(settings, "{") && strings.HasSuffix(settings, "}") {
		parsed, err := decodeObject([]byte(settings))
		if err != nil {
			return nil, "", types.NewCLIConnectionErrorWithCause("failed to load settings", err)
		}
		return parsed, "", nil
	}

	path := settings
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	data, err := os.ReadFile(path) // #nosec G304 -- the caller chooses the settings file
	if err != nil {
		var pathErr *fs.PathError
		if strings.Contains(settings, "{") && errors.As(err, &pathErr) {
			// Probably malformed inline JSON, which can hold secrets, so leave
			// out the text the error quotes as a file name.
			err = pathErr.Err
		}
		return nil, "", types.NewCLIConnectionErrorWithCause("failed to load settings", err)
	}
	parsed, err := decodeObject(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if err != nil {
		return nil, "", types.NewCLIConnectionErrorWithCause(fmt.Sprintf("failed to load settings from %s", path), err)
	}

	resolved, err := filepath.Abs(path)
	if err == nil {
		resolved, err = filepath.EvalSymlinks(resolved)
	}
	if err != nil {
		return nil, "", types.NewCLIConnectionErrorWithCause("failed to resolve the settings file path", err)
	}
	makePathsAbsolute(parsed, filepath.Dir(resolved))
	return parsed, resolved, nil
}

// decodeObject parses a JSON object, keeping numbers as written.
func decodeObject(data []byte) (map[string]interface{}, error) {
	// Unmarshal first: unlike a Decoder it rejects trailing data.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, err
	}
	if probe == nil {
		return nil, errors.New("settings must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var object map[string]interface{}
	if err := decoder.Decode(&object); err != nil {
		return nil, err
	}
	return object, nil
}

// mergeSandboxSettings merges the sandbox option over the settings' block.
func mergeSandboxSettings(base, option map[string]interface{}) map[string]interface{} {
	merged := mergeSandboxBlock(base, option, "")

	optionNetwork, _ := option["network"].(map[string]interface{})
	mergedNetwork, _ := merged["network"].(map[string]interface{})
	_, setsAllowed := optionNetwork["allowedDomains"]
	denied, _ := optionNetwork["deniedDomains"].([]interface{})
	if setsAllowed || len(denied) > 0 {
		// Traffic sent to the settings' own proxy would skip these lists.
		for _, port := range []string{"httpProxyPort", "socksProxyPort"} {
			if _, ok := optionNetwork[port]; !ok {
				delete(mergedNetwork, port)
			}
		}
	}
	return merged
}

// mergeSandboxBlock returns base with option's keys over it. Nested objects
// merge key by key; the lists in sandboxCombinedLists are combined.
func mergeSandboxBlock(base, option map[string]interface{}, path string) map[string]interface{} {
	merged := make(map[string]interface{}, len(base)+len(option))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range option {
		keyPath := key
		if path != "" {
			keyPath = path + "." + key
		}
		switch value := value.(type) {
		case []interface{}:
			if existing, ok := merged[key].([]interface{}); ok && sandboxCombinedLists[keyPath] {
				merged[key] = combineLists(existing, value)
				continue
			}
		case map[string]interface{}:
			if existing, ok := merged[key].(map[string]interface{}); ok && !sandboxReplacedWhole[keyPath] {
				merged[key] = mergeSandboxBlock(existing, value, keyPath)
				continue
			}
		}
		merged[key] = value
	}
	return merged
}

// combineLists returns base followed by option without repeated strings.
func combineLists(base, option []interface{}) []interface{} {
	combined := make([]interface{}, 0, len(base)+len(option))
	seen := make(map[string]bool)
	for _, list := range [][]interface{}{base, option} {
		for _, entry := range list {
			if s, ok := entry.(string); ok {
				if seen[s] {
					continue
				}
				seen[s] = true
			}
			combined = append(combined, entry)
		}
	}
	return combined
}

var (
	homeRelativePath = regexp.MustCompile(`^~($|/)`)
	// windowsHomeRelativePath also matches variables such as %APPDATA%, which
	// the CLI expands on Windows only.
	windowsHomeRelativePath = regexp.MustCompile(`^(~($|[\\/])|%\w+%)`)
	// folderRule matches a Read or Edit rule whose path starts from the
	// settings file's folder: "/a", but not the absolute "//a".
	folderRule       = regexp.MustCompile(`^(Read|Edit)\(/([^/]|$)`)
	leadingSlashes   = regexp.MustCompile(`^/+`)
	patternSpecials  = regexp.MustCompile(`[\\*]`)
	ruleTextSpecials = regexp.MustCompile(`[\\()]`)
)

// makePathsAbsolute rewrites the paths that are relative to a settings file's
// folder. The CLI resolves those in inline settings from a temporary folder, so
// a deny rule from the file would otherwise stop matching.
func makePathsAbsolute(settings map[string]interface{}, folder string) {
	expanded := homeRelativePath
	if runtime.GOOS == "windows" {
		expanded = windowsHomeRelativePath
	}
	absolutePath := func(path string) string {
		trimmed := strings.TrimSpace(path)
		if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || expanded.MatchString(trimmed) {
			return path
		}
		return folder + string(filepath.Separator) + trimmed
	}
	absoluteRule := func(rule string) string {
		if !folderRule.MatchString(rule) {
			return rule
		}
		return strings.Replace(rule, "(", "("+rulePath(folder), 1)
	}

	sandbox, _ := settings["sandbox"].(map[string]interface{})
	filesystem, _ := sandbox["filesystem"].(map[string]interface{})
	for _, key := range []string{"allowRead", "allowWrite", "denyRead", "denyWrite"} {
		rewriteStrings(filesystem[key], absolutePath)
	}
	permissions, _ := settings["permissions"].(map[string]interface{})
	for _, key := range []string{"allow", "ask", "deny"} {
		rewriteStrings(permissions[key], absoluteRule)
	}
	credentials, _ := sandbox["credentials"].(map[string]interface{})
	files, _ := credentials["files"].([]interface{})
	for _, file := range files {
		if entry, ok := file.(map[string]interface{}); ok {
			if path, ok := entry["path"].(string); ok {
				entry["path"] = absolutePath(path)
			}
		}
	}
}

// rewriteStrings applies rewrite, in place, to the strings of a JSON list.
func rewriteStrings(list interface{}, rewrite func(string) string) {
	entries, _ := list.([]interface{})
	for i, entry := range entries {
		if s, ok := entry.(string); ok {
			entries[i] = rewrite(s)
		}
	}
}

// rulePath spells an absolute path as permission rules do: //home/a, or C:/a on
// Windows, escaped for the gitignore-style pattern and the Tool(...) around it.
func rulePath(path string) string {
	pattern := leadingSlashes.ReplaceAllString(filepath.ToSlash(path), "//")
	pattern = patternSpecials.ReplaceAllString(pattern, `\$0`)
	pattern = strings.ReplaceAll(pattern, "[", "[[]")
	return ruleTextSpecials.ReplaceAllString(pattern, `\$0`)
}

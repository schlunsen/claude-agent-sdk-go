package transport

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/schlunsen/claude-agent-sdk-go/types"
)

// applySkillsDefaults returns the allowed tools and setting sources to use
// given the Skills option. The CLI has no skills flag: "all" allows the Skill
// tool, and a list allows Skill(name) for each entry (Query also sends the list
// in the initialize request, which hides the other skills). Either way unset
// setting sources default to user and project, so the CLI finds the skills.
// The options are not modified.
func (t *SubprocessCLITransport) applySkillsDefaults() ([]string, []types.SettingSource, error) {
	allowed := append([]string(nil), t.options.AllowedTools...)
	sources := t.options.SettingSources

	var rules []string
	switch skills := NormalizeSkills(t.options.Skills).(type) {
	case nil:
		return allowed, sources, nil
	case string:
		if skills != "all" {
			return nil, nil, types.NewCLIConnectionError(fmt.Sprintf(
				"invalid Skills option %q: pass \"all\" or a []string of skill names", skills))
		}
		rules = []string{"Skill"}
	case []string:
		for _, name := range skills {
			if err := validateSkillName(name); err != nil {
				return nil, nil, err
			}
			rules = append(rules, "Skill("+name+")")
		}
	default:
		return nil, nil, types.NewCLIConnectionError(fmt.Sprintf(
			"invalid Skills option of type %T: pass \"all\" or a []string of skill names", skills))
	}

	present := make(map[string]bool, len(allowed))
	for _, tool := range allowed {
		present[tool] = true
	}
	for _, rule := range rules {
		if !present[rule] {
			present[rule] = true
			allowed = append(allowed, rule)
		}
	}
	if sources == nil {
		sources = []types.SettingSource{types.SettingSourceUser, types.SettingSourceProject}
	}
	return allowed, sources, nil
}

// validateSkillName rejects names that cannot ride safely in a Skill(name)
// rule. The CLI splits --allowedTools on commas and spaces outside parentheses
// and honors no escapes there, so a name with a delimiter could add permission
// rules of its own. Names that could never match a skill are rejected too, so
// a dead rule fails here instead of silently granting nothing.
func validateSkillName(name string) error {
	invalid := func(reason string) error {
		return types.NewCLIConnectionError(fmt.Sprintf("invalid skill name %q: %s", name, reason))
	}
	switch {
	case strings.TrimSpace(name) == "":
		return invalid("skill names must not be empty")
	case !utf8.ValidString(name):
		return invalid("not valid UTF-8")
	case name != strings.TrimSpace(name):
		return invalid("leading or trailing whitespace can never match")
	case strings.ContainsFunc(name, func(r rune) bool {
		return strings.ContainsRune("(),\ufeff", r) || unicode.IsControl(r)
	}):
		return invalid("parentheses, commas, control characters and byte-order marks are not allowed")
	case name == "*":
		return invalid(`use "all" to enable every skill`)
	case strings.HasSuffix(name, ":*"), strings.HasSuffix(name, " *"):
		return invalid("wildcards are not allowed; list each skill by its exact name")
	case strings.HasPrefix(name, "/"):
		return invalid("use the skill's name, not its slash-command form")
	case strings.Contains(name, `\\`):
		return invalid("consecutive backslashes are not allowed")
	case strings.HasSuffix(name, `\`):
		return invalid("names may not end with a backslash")
	}
	return nil
}

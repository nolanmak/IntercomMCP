package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/nolanmak/IntercomMCP/internal/config"
)

// hookTimeout: UserPromptSubmit may forward a prompt to another agent (/switch,
// D32), so it gets 900 s; every other hook stays short.
func hookTimeout(event string) int {
	if event == "UserPromptSubmit" {
		return 900
	}
	return 10
}

// claudeSwitchRules let Claude run ask and switch without prompting (§8.5).
var claudeSwitchRules = []string{"Bash(intercom ask:*)", "Bash(intercom switch:*)"}

const switchCommand = `---
description: Talk to another agent in this session (claude, codex, google, glm), or switch back
argument-hint: <claude|codex|google|glm|back> [message]
allowed-tools: Bash(intercom switch:*)
---
<!-- managed by intercom setup -->
Run this with the Bash tool, with timeout 600000:

intercom switch "$ARGUMENTS"

Then print its output verbatim and nothing else. If it printed an agent's reply, start your answer with that agent's name and a colon.
`

func claudeSettingsPath() string { return filepath.Join(home(), ".claude", "settings.json") }

func readSettingsJSON(path string) (map[string]any, error) {
	m := map[string]any{}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &m)
	} else if os.IsNotExist(err) {
		err = nil
	}
	return m, err
}

func writeSettings(path string, m map[string]any) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

func allowList(m map[string]any) (map[string]any, []any) {
	perms, _ := m["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
		m["permissions"] = perms
	}
	allow, _ := perms["allow"].([]any)
	return perms, allow
}

// installClaudeSwitch writes the /switch command and adds the ask/switch rules,
// recording only the rules intercom itself added.
func installClaudeSwitch(bin string) error {
	dir := filepath.Join(home(), ".claude", "commands")
	_ = os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "switch.md"), []byte(switchCommand), 0o644); err != nil {
		return err
	}
	m, err := readSettingsJSON(claudeSettingsPath())
	if err != nil {
		return err
	}
	perms, allow := allowList(m)
	cfg, _ := config.Load()
	for _, r := range claudeSwitchRules {
		if !slices.Contains(allow, any(r)) {
			allow = append(allow, r)
			if cfg != nil && !slices.Contains(cfg.OwnedRules, r) {
				cfg.OwnedRules = append(cfg.OwnedRules, r)
			}
		}
	}
	perms["allow"] = allow
	if cfg != nil {
		_ = cfg.Save()
	}
	return writeSettings(claudeSettingsPath(), m)
}

// removeClaudeSwitch undoes installClaudeSwitch, keeping rules the user added.
func removeClaudeSwitch() error {
	_ = os.Remove(filepath.Join(home(), ".claude", "commands", "switch.md"))
	m, err := readSettingsJSON(claudeSettingsPath())
	if err != nil {
		return err
	}
	perms, allow := allowList(m)
	cfg, _ := config.Load()
	var keep []any
	for _, a := range allow {
		s, _ := a.(string)
		if cfg != nil && slices.Contains(claudeSwitchRules, s) && slices.Contains(cfg.OwnedRules, s) {
			continue
		}
		keep = append(keep, a)
	}
	perms["allow"] = keep
	if cfg != nil {
		cfg.OwnedRules = slices.DeleteFunc(cfg.OwnedRules, func(r string) bool { return slices.Contains(claudeSwitchRules, r) })
		_ = cfg.Save()
	}
	return writeSettings(claudeSettingsPath(), m)
}

const codexSwitchSkill = `---
name: switch
description: Talk to another agent in this Codex session (claude, codex, google, glm), or switch back. Use when the user types $switch.
---
<!-- managed by intercom setup -->
intercom's prompt hook handles ` + "`$switch …`" + ` before you see it and adds a note starting with
[intercom $switch] that says exactly what to print. Print that text verbatim and nothing else. Do
not run intercom yourself: the sandbox can't reach the intercom daemon.

If there is no [intercom $switch] note, tell the user: "intercom's Codex hook didn't run. Run
` + "`intercom setup`" + `, restart Codex and choose Trust all at Hooks need review, then try $switch again."
`

// installCodexSwitchSkill writes the $switch skill for Codex (custom slash
// commands aren't supported there; skills are invoked with $).
func installCodexSwitchSkill() error {
	dir := filepath.Join(codexHome(), "skills", "switch")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(codexSwitchSkill), 0o644)
}

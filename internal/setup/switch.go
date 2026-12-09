package setup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/skill"
)

const switchCommand = `---
description: Talk to another agent from this session
allowed-tools: Bash(intercom switch:*)
---
<!-- managed by intercom setup -->

Run ` + "`intercom switch $ARGUMENTS`" + ` using the Bash tool with a timeout of 600000 ms.
Pass the arguments as provided, quoting any prompt as literal text. Print the command's output verbatim.
`

func installClaudeSwitch() error {
	dir := filepath.Join(home(), ".claude")
	command := filepath.Join(dir, "commands", "switch.md")
	oldCommand, err := os.ReadFile(command)
	switch {
	case errors.Is(err, os.ErrNotExist), err == nil && strings.Contains(string(oldCommand), skill.Marker):
		if err := os.MkdirAll(filepath.Dir(command), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(command, []byte(switchCommand), 0o644); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		return errors.New("~/.claude/commands/switch.md already belongs to the user")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "settings.json")
	settings := map[string]any{}
	before, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(before, &settings); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if settings == nil {
		settings = map[string]any{}
	}
	permissions, _ := settings["permissions"].(map[string]any)
	if permissions == nil {
		permissions = map[string]any{}
	}
	allow, _ := permissions["allow"].([]any)
	changed := false
	for _, rule := range []string{"Bash(intercom ask:*)", "Bash(intercom switch:*)"} {
		if slices.ContainsFunc(allow, func(entry any) bool { return entry == rule }) {
			continue
		}
		changed = true
		allow = append(allow, rule)
		if !slices.Contains(cfg.OwnedRules, rule) {
			cfg.OwnedRules = append(cfg.OwnedRules, rule)
		}
	}
	if !changed {
		return nil
	}
	permissions["allow"] = allow
	settings["permissions"] = permissions
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := cfg.Save(); err != nil {
		if before == nil {
			return errors.Join(err, os.Remove(path))
		}
		return errors.Join(err, os.WriteFile(path, before, 0o600))
	}
	return nil
}

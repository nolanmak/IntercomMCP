package setup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/skill"
)

const claudeAgentRule = "Bash(intercom agent:*)"

func validateInterface(agent, mode string) error {
	if mode != "mcp" && mode != "cli" {
		return fmt.Errorf("interface must be cli or mcp, got %q", mode)
	}
	switch agent {
	case "claude":
		return nil
	case "codex":
		if mode == "cli" {
			return errors.New("Codex stays on MCP: its read-only and workspace-write sandboxes block the intercom daemon socket (spike S9), so `intercom agent` commands cannot work there")
		}
		return nil
	default:
		return fmt.Errorf("interface switching is only supported for claude and codex, got %q", agent)
	}
}

// Interface shows or switches the interface for the requested agents.
func Interface(args []string) int {
	agents := []string{"claude", "codex"}
	if len(args) > 1 {
		agents = args[1:]
	}
	if len(args) != 0 {
		for _, agent := range agents {
			if err := validateInterface(agent, args[0]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
		}
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(args) == 0 {
		for _, agent := range append(agents, "gemini", "opencode") {
			fmt.Printf("%s: %s\n", agent, cfg.InterfaceFor(agent))
		}
		return 0
	}
	bin := binPath()
	if args[0] == "cli" {
		if err := installIntercomLink(bin); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	for _, agent := range agents {
		if err := applyInterface(cfg, bin, agent, args[0]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if agent == "claude" {
			printClaudeStart(args[0])
		}
	}
	fmt.Println("Restart open agent sessions to pick up the interface change.")
	return 0
}

func printClaudeStart(mode string) {
	if mode == "cli" {
		fmt.Println("  • Start Claude with `claude`. Idle channel push is off in CLI mode; use tmux for idle delivery.")
		return
	}
	fmt.Println("  • Start Claude with `ic-claude` for idle channel push and confirm the one-time development-channel prompt.")
}

func skillPath(agent string) string {
	dir := filepath.Join(home(), ".claude")
	if agent == "codex" {
		dir = codexHome()
	}
	return filepath.Join(dir, "skills", "intercom", "SKILL.md")
}

func applyInterface(cfg *config.Config, bin, agent, mode string) error {
	if err := validateInterface(agent, mode); err != nil {
		return err
	}
	content := skill.Content
	if mode == "cli" {
		content = skill.CLIContent
	}
	if err := writeSkill(skillPath(agent), content); err != nil {
		return err
	}
	if agent == "codex" {
		if err := installCodex(bin, mode); err != nil {
			return err
		}
		if err := installCodexSwitchSkill(); err != nil {
			return err
		}
	} else if mode == "cli" {
		if err := removeClaudeMCP(); err != nil {
			return err
		}
		if err := removeClaudeLauncher(); err != nil {
			return err
		}
	} else {
		if err := registerClaudeMCP(bin); err != nil {
			return err
		}
		if err := installLauncher(bin); err != nil {
			return err
		}
	}
	if agent == "claude" {
		if err := updateClaudeAgentRule(cfg, mode == "cli"); err != nil {
			return err
		}
	}
	if cfg.Interface == nil {
		cfg.Interface = make(map[string]string)
	}
	cfg.Interface[agent] = mode
	return cfg.Save()
}

func removeClaudeMCP() error {
	out, err := exec.Command("claude", "mcp", "remove", "--scope", "user", "intercom").CombinedOutput()
	if err != nil && !strings.Contains(strings.ToLower(string(out)), "no mcp server found") {
		return fmt.Errorf("claude mcp remove: %w: %s", err, out)
	}
	return nil
}

func claudeLauncherPath() string { return filepath.Join(home(), ".local", "bin", "ic-claude") }

func removeClaudeLauncher() error {
	path := claudeLauncherPath()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !isManagedClaudeLauncher(b) {
		return fmt.Errorf("%s is not managed by intercom", path)
	}
	return os.Remove(path)
}

func isManagedClaudeLauncher(b []byte) bool {
	return strings.Contains(string(b), "# Claude Code with intercom's channel,") &&
		strings.Contains(string(b), "# Installed by ")
}

func updateClaudeAgentRule(cfg *config.Config, cli bool) error {
	path := claudeSettingsPath()
	settings, err := readSettingsJSON(path)
	if err != nil {
		return err
	}
	perms, allow := allowList(settings)
	owned := slices.Contains(cfg.OwnedRules, claudeAgentRule)
	index := slices.Index(allow, any(claudeAgentRule))
	switch {
	case cli && index < 0:
		perms["allow"] = append(allow, claudeAgentRule)
		if !owned {
			cfg.OwnedRules = append(cfg.OwnedRules, claudeAgentRule)
			if err := cfg.Save(); err != nil {
				return err
			}
		}
	case !cli && owned:
		if index >= 0 {
			perms["allow"] = slices.Delete(allow, index, index+1)
		}
		cfg.OwnedRules = slices.DeleteFunc(cfg.OwnedRules, func(rule string) bool { return rule == claudeAgentRule })
	default:
		return nil
	}
	return writeSettings(path, settings)
}

func intercomLinkPath() string { return filepath.Join(home(), ".local", "bin", "intercom") }

func installIntercomLink(bin string) error {
	path := intercomLinkPath()
	if pointsToBinary(path, bin) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Symlink fails if a user-owned file or link already occupies the path.
	return os.Symlink(bin, path)
}

func pointsToBinary(path, bin string) bool {
	if _, err := os.Readlink(path); err != nil {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	return err == nil && target == bin
}

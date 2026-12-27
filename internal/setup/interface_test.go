package setup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/config"
)

func TestClaudeInterfaceRoundTrip(t *testing.T) {
	for _, userRule := range []bool{false, true} {
		name := "owned"
		if userRule {
			name = "user"
		}
		t.Run(name, func(t *testing.T) {
			h := t.TempDir()
			t.Setenv("HOME", h)
			t.Setenv("INTERCOM_HOME", filepath.Join(h, "intercom"))
			t.Setenv("PATH", h)
			const claude = `#!/bin/sh
case "$*" in
"mcp remove --scope user intercom")
	if [ ! -f "$HOME/registered" ]; then
		echo "No MCP server found with name: intercom"
		exit 1
	fi
	/bin/rm "$HOME/registered"
	;;
"mcp add --scope user intercom -- "*" mcp --agent claude")
	: > "$HOME/registered"
	;;
*) exit 9 ;;
esac
`
			if err := os.WriteFile(filepath.Join(h, "claude"), []byte(claude), 0o755); err != nil {
				t.Fatal(err)
			}
			settings := map[string]any{"model": "user-model"}
			perms, allow := allowList(settings)
			allow = append(allow, "Bash(git status)")
			if userRule {
				allow = append(allow, "Bash(intercom agent:*)")
			}
			perms["allow"] = allow
			if err := writeSettings(claudeSettingsPath(), settings); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"mcp", "cli", "cli", "mcp", "mcp"} {
				if code := Interface([]string{mode, "claude"}); code != 0 {
					t.Fatalf("%s: exit %d", mode, code)
				}
				cfg, err := config.Load()
				if err != nil || cfg.InterfaceFor("claude") != mode {
					t.Fatalf("stored interface: %+v, %v", cfg, err)
				}
				if slices.Contains(cfg.OwnedRules, "Bash(intercom agent:*)") != (!userRule && mode == "cli") {
					t.Fatalf("unexpected ownership in %s: %v", mode, cfg.OwnedRules)
				}
				if fileExists(filepath.Join(h, "registered")) != (mode == "mcp") {
					t.Fatalf("unexpected MCP registration in %s", mode)
				}
				if mode == "cli" && !pointsToBinary(intercomLinkPath(), binPath()) {
					t.Fatal("missing CLI link")
				}
				b, err := os.ReadFile(claudeSettingsPath())
				want := 0
				if userRule || mode == "cli" {
					want = 1
				}
				if err != nil || strings.Count(string(b), "Bash(intercom agent:*)") != want ||
					!strings.Contains(string(b), "user-model") || !strings.Contains(string(b), "Bash(git status)") {
					t.Fatalf("settings after %s: %s (%v)", mode, b, err)
				}
				if fileExists(filepath.Join(h, ".local", "bin", "ic-claude")) != (mode == "mcp") {
					t.Fatalf("unexpected launcher state for %s", mode)
				}
				skill, err := os.ReadFile(filepath.Join(h, ".claude", "skills", "intercom", "SKILL.md"))
				if err != nil || strings.Contains(string(skill), "intercom agent await") != (mode == "cli") {
					t.Fatalf("wrong skill for %s: %v", mode, err)
				}
			}
			t.Setenv("CODEX_HOME", filepath.Join(h, "unused-codex"))
			setups := []struct {
				flags []string
				want  string
			}{
				{[]string{"--interface", "cli"}, "cli"},
				{nil, "cli"},
				{[]string{"--interface", "mcp"}, "mcp"},
			}
			for _, run := range setups {
				args := append([]string{"--local", "--no-service"}, run.flags...)
				if code := Setup(args, nil); code != 0 {
					t.Fatalf("setup %v: exit %d", args, code)
				}
				cfg, err := config.Load()
				if err != nil || cfg.InterfaceFor("claude") != run.want ||
					fileExists(filepath.Join(h, "registered")) != (run.want == "mcp") {
					t.Fatalf("setup %v: got config %+v, %v", args, cfg, err)
				}
			}
		})
	}
}

func TestCodexInterfaceRefusalPreservesConfig(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("INTERCOM_HOME", filepath.Join(h, "intercom"))
	t.Setenv("CODEX_HOME", h)
	path := filepath.Join(h, "config.toml")
	user := "model = \"gpt\"\n\n[mcp_servers.user]\ncommand = \"user\"\n"
	if err := os.WriteFile(path, []byte(user), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if code := Interface([]string{"mcp", "codex"}); code != 0 {
			t.Fatalf("mcp: exit %d", code)
		}
	}
	before, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(before), user) || strings.Count(string(before), codexBegin) != 1 {
		t.Fatalf("Codex config: %s", before)
	}
	for _, agent := range []string{"codex", "gemini", "opencode"} {
		if code := Interface([]string{"cli", agent}); code != 2 {
			t.Fatalf("cli %s: exit %d", agent, code)
		}
	}
	if code := Setup([]string{"--local", "--no-service", "--interface", "cli"}, nil); code != 2 {
		t.Fatalf("setup cli: exit %d", code)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("refusal changed Codex config")
	}
}

func TestCodexManagedBlockRoundTrip(t *testing.T) {
	h := t.TempDir()
	t.Setenv("CODEX_HOME", h)
	path := filepath.Join(h, "config.toml")
	before := "model = \"gpt\"\n\n"
	after := "\n[mcp_servers.user]\ncommand = \"user\"\n"
	if err := os.WriteFile(path, []byte(before+CodexBlock("/opt/intercom")+after), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"cli", "cli", "mcp", "mcp"} {
		if err := installCodex("/opt/intercom", mode); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		s := string(b)
		if err != nil || !strings.HasPrefix(s, before) || !strings.HasSuffix(s, after) ||
			strings.Count(s, "hook codex Stop") != 1 || strings.Count(s, codexBegin) != 1 ||
			strings.Contains(s, "[mcp_servers.intercom.tools.reply]") != (mode == "mcp") {
			t.Fatalf("Codex config after %s: %s (%v)", mode, s, err)
		}
	}
}

// S9 measured this, so the refusal says what blocks it and what to use, not that a check is pending.
func TestCodexInterfaceRefusalGivesTheReason(t *testing.T) {
	err := validateInterface("codex", "cli")
	if err == nil {
		t.Fatal("codex cli was accepted")
	}
	for _, want := range []string{"S9", "sandbox", "socket", "MCP"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not mention %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "until") {
		t.Errorf("%q reads as pending", err)
	}
}

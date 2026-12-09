package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestClaudeHooksMergeIdempotent(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	p := filepath.Join(h, ".claude", "settings.json")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte(`{"model":"x","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`), 0o600)
	for i := 0; i < 2; i++ {
		if err := installClaudeHooks("/usr/local/bin/intercom"); err != nil {
			t.Fatal(err)
		}
	}
	var s map[string]any
	b, _ := os.ReadFile(p)
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s["model"] != "x" {
		t.Fatal("other settings must be kept")
	}
	stop := s["hooks"].(map[string]any)["Stop"].([]any)
	if len(stop) != 2 || !strings.Contains(string(b), "say done") {
		t.Fatalf("want user hook + one intercom hook, got %s", b)
	}
	if strings.Count(string(b), "hook claude Stop\"") != 1 {
		t.Fatal("intercom hook duplicated")
	}
}

func TestCodexBlockIsValidTOMLAlongsideUserConfig(t *testing.T) {
	h := t.TempDir()
	t.Setenv("CODEX_HOME", h)
	p := filepath.Join(h, "config.toml")
	user := "model = \"gpt\"\n\n[features]\nhooks = true\n\n[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = \"say hi\"\n"
	_ = os.WriteFile(p, []byte(user), 0o600)
	for i := 0; i < 2; i++ {
		if err := installCodex("/opt/intercom"); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(p)
	var v map[string]any
	if _, err := toml.Decode(string(b), &v); err != nil {
		t.Fatalf("invalid TOML: %v\n%s", err, b)
	}
	if strings.Count(string(b), codexBegin) != 1 {
		t.Fatal("managed block duplicated")
	}
	stops := v["hooks"].(map[string]any)["Stop"].([]map[string]any)
	if len(stops) != 2 {
		t.Fatalf("want user Stop hook + intercom's, got %d", len(stops))
	}
	srv := v["mcp_servers"].(map[string]any)["intercom"].(map[string]any)
	if srv["tool_timeout_sec"].(int64) != 660 {
		t.Fatal("tool timeout")
	}
}

func TestIsIntercomHook(t *testing.T) {
	for _, c := range []string{"intercom hook claude Stop", "/usr/local/bin/intercom hook codex Stop", "'/a b/intercom' hook claude Stop"} {
		if !isIntercomHook(c) {
			t.Errorf("%q", c)
		}
	}
	if isIntercomHook("say intercom") {
		t.Error("false positive")
	}
}

func TestGeminiAndOpencodeSetup(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("OPENCODE_CONFIG_DIR", filepath.Join(h, "oc"))
	_ = os.MkdirAll(filepath.Join(h, ".gemini"), 0o755)
	_ = os.WriteFile(filepath.Join(h, ".gemini", "settings.json"), []byte(`{"theme":"x","mcpServers":{"other":{"command":"o"}}}`), 0o600)
	for i := 0; i < 2; i++ {
		if err := installGemini("/opt/intercom"); err != nil {
			t.Fatal(err)
		}
		if err := installOpencodeLauncher("/opt/intercom"); err != nil {
			t.Fatal(err)
		}
		if err := installOpencodeMCP("/opt/intercom"); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(h, ".gemini", "settings.json"))
	var g map[string]any
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if g["theme"] != "x" || g["mcpServers"].(map[string]any)["other"] == nil || g["hooksConfig"].(map[string]any)["enabled"] != true {
		t.Fatalf("gemini settings: %s", b)
	}
	if strings.Count(string(b), "hook gemini AfterAgent") != 1 {
		t.Fatal("duplicate gemini hook")
	}
	pl, _ := os.ReadFile(filepath.Join(h, ".local", "bin", "ic-opencode"))
	if !strings.Contains(string(pl), "/opt/intercom launch opencode") {
		t.Fatalf("launcher: %s", pl)
	}
	oc, _ := os.ReadFile(filepath.Join(h, "oc", "opencode.json"))
	if !strings.Contains(string(oc), `"--agent"`) {
		t.Fatalf("opencode.json: %s", oc)
	}
}

func TestUpdateAgentDefinitions(t *testing.T) {
	p := updatePlist("/opt/x/intercom")
	for _, want := range []string{"<string>ai.intercom.update</string>", "<string>/opt/x/intercom</string><string>update</string><string>--quiet</string>", "<key>StartInterval</key><integer>600</integer>", "<key>RunAtLoad</key><true/>", "update.log"} {
		if !strings.Contains(p, want) {
			t.Errorf("plist missing %q:\n%s", want, p)
		}
	}
	svc, timer := updateSystemdUnits("/opt/x/intercom")
	if !strings.Contains(svc, "ExecStart=/opt/x/intercom update --quiet") || !strings.Contains(timer, "OnUnitActiveSec=10min") || !strings.Contains(timer, "OnBootSec=") {
		t.Fatalf("systemd:\n%s\n%s", svc, timer)
	}
}

func TestClaudeSwitchSetup(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("INTERCOM_HOME", filepath.Join(h, ".intercom"))
	p := filepath.Join(h, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"permissions":{"allow":["Bash(intercom ask:*)","Bash(other:*)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := installClaudeHooks("/opt/intercom"); err != nil {
			t.Fatal(err)
		}
		if err := installClaudeSwitch(); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(b), "Bash(intercom switch:*)") != 1 ||
		strings.Count(string(b), "Bash(intercom ask:*)") != 1 ||
		!strings.Contains(string(b), "Bash(other:*)") ||
		strings.Count(string(b), `"timeout": 900`) != 1 {
		t.Fatalf("unexpected settings: %s", b)
	}
	b, err = os.ReadFile(filepath.Join(h, ".intercom", "config.toml"))
	if err != nil || !strings.Contains(string(b), "Bash(intercom switch:*)") || strings.Contains(string(b), "Bash(intercom ask:*)") {
		t.Fatalf("unexpected ownership: %s (%v)", b, err)
	}
	b, err = os.ReadFile(filepath.Join(h, ".claude", "commands", "switch.md"))
	if err != nil || !strings.Contains(string(b), "intercom switch $ARGUMENTS") || !strings.Contains(string(b), "600000") {
		t.Fatalf("unexpected slash command: %s (%v)", b, err)
	}
}

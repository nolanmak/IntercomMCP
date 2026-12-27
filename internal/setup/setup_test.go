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
		if err := installCodex("/opt/intercom", "mcp"); err != nil {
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

func TestClaudeSwitchInstall(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("INTERCOM_HOME", filepath.Join(h, ".intercom"))
	_ = os.MkdirAll(filepath.Join(h, ".claude"), 0o755)
	user := `{"permissions":{"allow":["Bash(intercom ask:*)","Bash(git status)"]}}`
	_ = os.WriteFile(filepath.Join(h, ".claude", "settings.json"), []byte(user), 0o600)
	if err := installClaudeHooks("/bin/intercom"); err != nil {
		t.Fatal(err)
	}
	if err := installClaudeSwitch("/bin/intercom"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(h, ".claude", "settings.json"))
	s := string(b)
	if !strings.Contains(s, `"Bash(intercom switch:*)"`) || strings.Count(s, `"Bash(intercom ask:*)"`) != 1 {
		t.Fatalf("allow rules:\n%s", s)
	}
	var st map[string]any
	_ = json.Unmarshal(b, &st)
	ups := st["hooks"].(map[string]any)["UserPromptSubmit"].([]any)
	timeout := ups[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)["timeout"]
	if timeout != float64(900) {
		t.Fatalf("UserPromptSubmit timeout %v", timeout)
	}
	cmd, err := os.ReadFile(filepath.Join(h, ".claude", "commands", "switch.md"))
	if err != nil || !strings.Contains(string(cmd), `intercom switch "$ARGUMENTS"`) || !strings.Contains(string(cmd), "Bash(intercom switch:*)") {
		t.Fatalf("switch.md: %s %v", cmd, err)
	}
	// Removing: only the rule intercom added goes; the user's own ask rule stays.
	if err := removeClaudeSwitch(); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(h, ".claude", "settings.json"))
	if strings.Contains(string(b), "intercom switch") || !strings.Contains(string(b), "intercom ask") || !strings.Contains(string(b), "git status") {
		t.Fatalf("after remove:\n%s", b)
	}
}

// setup run by the update job itself must not unload that job (it would kill
// the running update and leave the job unloaded; seen live on two Macs).
func TestUpdateJobNotReloadedFromInsideItself(t *testing.T) {
	t.Setenv("XPC_SERVICE_NAME", "ai.intercom.update")
	if reloadUpdateJob() {
		t.Fatal("inside the update job: don't bootout/bootstrap it")
	}
	t.Setenv("XPC_SERVICE_NAME", "0")
	if !reloadUpdateJob() {
		t.Fatal("from a terminal: reload as before")
	}
}

func TestCodexSwitchInstall(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("CODEX_HOME", filepath.Join(h, ".codex"))
	if err := installCodexSwitchSkill(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(h, ".codex", "skills", "switch", "SKILL.md"))
	if err != nil || !strings.Contains(string(b), "name: switch") || !strings.Contains(string(b), "$switch") {
		t.Fatalf("skill: %s %v", b, err)
	}
	if !strings.Contains(codexBlock("/bin/intercom", "mcp"), "timeout = 900") {
		t.Fatalf("UserPromptSubmit needs a long timeout for $switch forwarding:\n%s", codexBlock("/bin/intercom", "mcp"))
	}
}

// Codex rewrites config.toml (e.g. when hooks are trusted) and drops our
// marker comments; setup must still recognise and replace its own entries
// (seen live on two Macs), and keep everything else.
func TestCodexUnmarkedIntercomEntriesReplaced(t *testing.T) {
	h := t.TempDir()
	t.Setenv("CODEX_HOME", h)
	old := `model = "gpt-6"

[mcp_servers.other]
command = "other-server"

[mcp_servers.intercom]
command = "/opt/homebrew/Caskroom/intercom/0.2.0/intercom"
args = ["mcp", "--agent", "codex"]
tool_timeout_sec = 660

[mcp_servers.intercom.tools.send]
approval_mode = "approve"

[[hooks.SessionStart]]
[[hooks.SessionStart.hooks]]
type = "command"
command = "/opt/homebrew/Caskroom/intercom/0.2.0/intercom hook codex SessionStart"

[[hooks.Stop]]
[[hooks.Stop.hooks]]
type = "command"
command = "/usr/local/bin/my-own-stop-hook"

[projects."/Users/me/code"]
trust_level = "trusted"
`
	_ = os.WriteFile(filepath.Join(h, "config.toml"), []byte(old), 0o600)
	if err := installCodex("/opt/intercom", "mcp"); err != nil {
		t.Fatalf("setup must adopt unmarked intercom entries: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(h, "config.toml"))
	s := string(b)
	if strings.Count(s, "[mcp_servers.intercom]") != 1 || strings.Contains(s, "Caskroom/intercom/0.2.0") {
		t.Fatalf("old intercom entries must be replaced:\n%s", s)
	}
	for _, keep := range []string{`model = "gpt-6"`, "[mcp_servers.other]", "my-own-stop-hook", `[projects."/Users/me/code"]`} {
		if !strings.Contains(s, keep) {
			t.Errorf("lost user config %q:\n%s", keep, s)
		}
	}
	var v map[string]any
	if _, err := toml.Decode(s, &v); err != nil {
		t.Fatalf("result is not valid TOML: %v\n%s", err, s)
	}
}

func TestAgySetup(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	dir := filepath.Join(h, ".gemini", "config")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "hooks.json"), []byte(`{"mine":{"Stop":[{"type":"command","command":"/bin/mine"}]}}`), 0o600)
	// What the README used to tell people to add by hand: no --agent, so its calls had no session.
	_ = os.WriteFile(filepath.Join(dir, "mcp_config.json"), []byte(`{"mcpServers":{"other":{"command":"o"},"intercom":{"command":"/old","args":["mcp"],"disabled":true}}}`), 0o600)
	if agyConfigured() {
		t.Fatal("configured before setup")
	}
	for i := 0; i < 2; i++ {
		if err := installAgy("/opt/my tools/intercom"); err != nil {
			t.Fatal(err)
		}
	}
	if !agyConfigured() {
		t.Fatal("not configured after setup")
	}
	hooks, _ := readJSON(filepath.Join(dir, "hooks.json"))
	ours, _ := hooks["intercom"].(map[string]any)
	if hooks["mine"] == nil || len(ours) != 3 {
		t.Fatalf("hooks: %v", hooks)
	}
	for _, ev := range []string{"SessionStart", "PreInvocation", "Stop"} {
		l, _ := ours[ev].([]any)
		if len(l) != 1 || l[0].(map[string]any)["command"] != "'/opt/my tools/intercom' hook agy "+ev {
			t.Errorf("%s: %v", ev, l)
		}
	}
	mcp, _ := readJSON(filepath.Join(dir, "mcp_config.json"))
	servers := mcp["mcpServers"].(map[string]any)
	ic := servers["intercom"].(map[string]any)
	if servers["other"] == nil || ic["command"] != "/opt/my tools/intercom" || len(ic["args"].([]any)) != 3 {
		t.Fatalf("mcp: %v", mcp)
	}
	if ic["disabled"] != true {
		t.Error("setup turned a server the user had disabled back on")
	}
}

func TestAgySetupLeavesUnreadableConfigAlone(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	path := filepath.Join(h, ".gemini", "config", "hooks.json")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte("// comment\n{}"), 0o600)
	if err := installAgy("/opt/intercom"); err == nil {
		t.Fatal("want an error")
	}
	if b, _ := os.ReadFile(path); string(b) != "// comment\n{}" {
		t.Fatalf("changed: %s", b)
	}
}

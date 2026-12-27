// Package setup implements `intercom setup` and `intercom doctor` (spec §12).
package setup

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/policy"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
	"github.com/nolanmak/IntercomMCP/skill"
)

// ClaudeEvents are the Claude Code hooks intercom installs (§6.4).
var ClaudeEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "StopFailure", "SessionEnd"}

// CodexEvents are the Codex hooks intercom installs (S3).
var CodexEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "Interrupt", "SessionEnd"}

// GeminiEvents are the Gemini CLI hooks intercom installs (#25).
var GeminiEvents = []string{"SessionStart", "BeforeAgent", "AfterAgent", "SessionEnd"}

// Tools are the MCP tools pre-approved in Codex.
var Tools = []string{"list_sessions", "send", "await", "reply", "peek_inbox", "set_name", "whoami"}

const (
	launchdLabel = "ai.intercom.daemon"
	codexBegin   = "# >>> intercom (managed by `intercom setup`; edits here are overwritten) >>>"
	codexEnd     = "# <<< intercom <<<"
)

type plan struct {
	dry   bool
	steps []string
}

func (p *plan) do(desc string, f func() error) error {
	p.steps = append(p.steps, desc)
	if p.dry {
		fmt.Println("would:", desc)
		return nil
	}
	if err := f(); err != nil {
		fmt.Printf("FAILED: %s: %v\n", desc, err)
		return err
	}
	fmt.Println("done: ", desc)
	return nil
}

func home() string { h, _ := os.UserHomeDir(); return h }

func binPath() string {
	p, err := os.Executable()
	if err != nil {
		return "intercom"
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// Setup runs `intercom setup`. login is called when the device isn't signed in.
func Setup(args []string, login func([]string) int) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "print what would change")
	local := fs.Bool("local", false, "skip hub sign-in (single-device use)")
	noService := fs.Bool("no-service", false, "don't install the background service")
	noAutoUpdate := fs.Bool("no-auto-update", false, "don't install the auto-update job")
	override := fs.String("interface", "", "agent interface: cli or mcp")
	if fs.Parse(args) != nil {
		return 2
	}
	p := &plan{dry: *dry}
	bin := binPath()
	failed := false
	step := func(desc string, f func() error) {
		if p.do(desc, f) != nil {
			failed = true
		}
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, claudeErr := exec.LookPath("claude")
	_, codexErr := exec.LookPath("codex")
	hasClaude := claudeErr == nil || fileExists(filepath.Join(home(), ".claude"))
	hasCodex := codexErr == nil || fileExists(codexHome())
	modes := map[string]string{}
	overrideSet := false
	fs.Visit(func(f *flag.Flag) { overrideSet = overrideSet || f.Name == "interface" })
	if overrideSet && *override != "cli" && *override != "mcp" {
		fmt.Fprintln(os.Stderr, "--interface must be cli or mcp")
		return 2
	}
	for _, agent := range []string{"claude", "codex"} {
		if (agent == "claude" && !hasClaude) || (agent == "codex" && !hasCodex) {
			continue
		}
		mode := *override
		if mode == "" {
			mode = cfg.InterfaceFor(agent)
		}
		if err := validateInterface(agent, mode); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		modes[agent] = mode
	}

	if !*local && !cfg.SignedIn() && !*dry {
		fmt.Println("Signing in to the hub (use --local to skip)…")
		if login(nil) != 0 {
			fmt.Println("Sign-in failed; continuing with local-only setup. Run `intercom login` later.")
		}
		cfg, err = config.Load()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if *noAutoUpdate {
		step("disable auto-update", func() error {
			cfg.SetAutoUpdate(false)
			return cfg.Save()
		})
	}
	if err := p.do("install ~/.local/bin/intercom link", func() error { return installIntercomLink(bin) }); err != nil {
		if modes["claude"] == "cli" {
			return 1
		}
		failed = true
	}
	if !*noService {
		switch runtime.GOOS {
		case "darwin":
			step("install launchd agent "+launchdLabel, func() error { return installLaunchd(bin) })
			if !*noAutoUpdate {
				step("install launchd agent "+updateLabel+" (checks GitHub releases every 10 minutes)", func() error { return installUpdateLaunchd(bin) })
			}
		case "linux":
			step("install systemd user service intercom.service (with lingering)", func() error { return installSystemd(bin) })
			if !*noAutoUpdate {
				step("install systemd timer intercom-update.timer (every 10 minutes)", func() error { return installUpdateSystemd(bin) })
			}
		default:
			fmt.Println("skip: no service manager support on", runtime.GOOS)
		}
	}

	if hasClaude {
		step("add intercom hooks to ~/.claude/settings.json", func() error { return installClaudeHooks(bin) })
		step("configure Claude's "+modes["claude"]+" interface", func() error {
			return applyInterface(cfg, bin, "claude", modes["claude"])
		})
	}
	if hasCodex {
		step("configure Codex hooks and "+modes["codex"]+" interface", func() error {
			return applyInterface(cfg, bin, "codex", modes["codex"])
		})
	}
	if hasClaude {
		step("install /switch and allow intercom ask/switch in Claude", func() error { return installClaudeSwitch(bin) })
	}
	if _, err := exec.LookPath("gemini"); err == nil || fileExists(filepath.Join(home(), ".gemini")) {
		step("add intercom hooks and MCP server to ~/.gemini/settings.json", func() error { return installGemini(bin) })
	}
	if hasAgy() {
		step("add intercom hooks and MCP server to "+agyConfigDir()+" (Antigravity CLI)", func() error { return installAgy(bin) })
	}
	if _, err := exec.LookPath("opencode"); err == nil || fileExists(opencodeDir()) {
		step("install launcher ~/.local/bin/ic-opencode (OpenCode reachable by intercom)", func() error { return installOpencodeLauncher(bin) })
		step("register MCP server 'intercom' in "+filepath.Join(opencodeDir(), "opencode.json"), func() error { return installOpencodeMCP(bin) })
	}
	if *dry {
		return 0
	}
	fmt.Println()
	fmt.Println("Next steps:")
	if hasClaude {
		printClaudeStart(modes["claude"])
	}
	fmt.Println("  • Start Codex once and choose \"Trust all\" when it says \"Hooks need review\".")
	fmt.Println("  • Start OpenCode with `ic-opencode` (OpenCode 1.18+) so intercom can reach it.")
	fmt.Println("  • Run `intercom doctor` to check everything.")
	if failed {
		return 1
	}
	return 0
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func codexHome() string {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	return filepath.Join(home(), ".codex")
}

// pathEnv is a PATH for the service that can find claude and codex.
func pathEnv() string {
	dirs := []string{}
	add := func(d string) {
		for _, x := range dirs {
			if x == d {
				return
			}
		}
		dirs = append(dirs, d)
	}
	for _, a := range []string{"claude", "codex", "gemini", "agy", "opencode", "tmux"} {
		if p, err := exec.LookPath(a); err == nil {
			add(filepath.Dir(p))
		}
	}
	for _, d := range []string{filepath.Join(home(), ".local", "bin"), "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"} {
		add(d)
	}
	return strings.Join(dirs, ":")
}

func installLaunchd(bin string) error {
	dir := filepath.Join(home(), "Library", "LaunchAgents")
	_ = os.MkdirAll(dir, 0o755)
	plist := filepath.Join(dir, launchdLabel+".plist")
	logf := filepath.Join(config.LogDir(), "daemon.log")
	body := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>daemon</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>%s</string>
    <key>INTERCOM_HOME</key><string>%s</string>
  </dict>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, launchdLabel, bin, pathEnv(), config.Home(), logf, logf)
	if err := os.WriteFile(plist, []byte(body), 0o644); err != nil {
		return err
	}
	uid := fmt.Sprint(os.Getuid())
	_ = exec.Command("launchctl", "bootout", "gui/"+uid+"/"+launchdLabel).Run()
	if out, err := exec.Command("launchctl", "bootstrap", "gui/"+uid, plist).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, out)
	}
	return waitDaemon()
}

func installSystemd(bin string) error {
	dir := filepath.Join(home(), ".config", "systemd", "user")
	_ = os.MkdirAll(dir, 0o755)
	unit := fmt.Sprintf(`[Unit]
Description=intercom daemon

[Service]
ExecStart=%s daemon
Restart=always
Environment=PATH=%s
Environment=INTERCOM_HOME=%s

[Install]
WantedBy=default.target
`, bin, pathEnv(), config.Home())
	if err := os.WriteFile(filepath.Join(dir, "intercom.service"), []byte(unit), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"--user", "daemon-reload"}, {"--user", "enable", "--now", "intercom.service"}, {"--user", "restart", "intercom.service"}} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	if u := os.Getenv("USER"); u != "" {
		_ = exec.Command("loginctl", "enable-linger", u).Run()
	}
	return waitDaemon()
}

func waitDaemon() error {
	for i := 0; i < 20; i++ {
		if _, err := sockapi.Call(sockapi.Request{Op: sockapi.OpPing}, time.Second); err == nil {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.New("daemon did not start; see ~/.intercom/logs/daemon.log")
}

// installClaudeHooks merges intercom's hooks into ~/.claude/settings.json,
// replacing earlier intercom entries and keeping everything else.
func installClaudeHooks(bin string) error {
	path := filepath.Join(home(), ".claude", "settings.json")
	settings := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &settings); err != nil {
			return fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
		_ = os.WriteFile(path+".intercom-backup", b, 0o600)
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	for _, ev := range ClaudeEvents {
		groups, _ := hooks[ev].([]any)
		groups = withoutIntercom(groups)
		groups = append(groups, map[string]any{"hooks": []any{map[string]any{
			"type": "command", "command": fmt.Sprintf("%s hook claude %s", shellQuote(bin), ev), "timeout": hookTimeout(ev),
		}}})
		hooks[ev] = groups
	}
	settings["hooks"] = hooks
	b, _ := json.MarshalIndent(settings, "", "  ")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// withoutIntercom drops hook commands that run `intercom hook` (ours).
func withoutIntercom(groups []any) []any {
	var out []any
	for _, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			out = append(out, g)
			continue
		}
		hs, _ := gm["hooks"].([]any)
		var keep []any
		for _, h := range hs {
			hm, _ := h.(map[string]any)
			cmd, _ := hm["command"].(string)
			if isIntercomHook(cmd) {
				continue
			}
			keep = append(keep, h)
		}
		if len(keep) == 0 && len(hs) > 0 {
			continue
		}
		gm["hooks"] = keep
		out = append(out, gm)
	}
	return out
}

var intercomHookRe = regexp.MustCompile(`(^|[/\s'"])intercom['"]? hook `)

func isIntercomHook(cmd string) bool { return intercomHookRe.MatchString(cmd) }

func shellQuote(s string) string {
	if regexp.MustCompile(`^[A-Za-z0-9_./-]+$`).MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func registerClaudeMCP(bin string) error {
	if _, err := exec.LookPath("claude"); err != nil {
		return errors.New("claude CLI not on PATH; add the MCP server later with: claude mcp add --scope user intercom -- " + bin + " mcp --agent claude")
	}
	_ = exec.Command("claude", "mcp", "remove", "--scope", "user", "intercom").Run()
	out, err := exec.Command("claude", "mcp", "add", "--scope", "user", "intercom", "--", bin, "mcp", "--agent", "claude").CombinedOutput()
	if err != nil {
		return fmt.Errorf("claude mcp add: %v: %s", err, out)
	}
	return nil
}

func installLauncher(bin string) error {
	dir := filepath.Join(home(), ".local", "bin")
	_ = os.MkdirAll(dir, 0o755)
	body := fmt.Sprintf(`#!/bin/sh
# Claude Code with intercom's channel, so messages arrive while the session is idle.
# Installed by %s setup.
export INTERCOM_CHANNEL=1
exec claude --dangerously-load-development-channels server:intercom "$@"
`, bin)
	path := claudeLauncherPath()
	if _, err := os.Lstat(path); err == nil {
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !isManagedClaudeLauncher(b) {
			return fmt.Errorf("%s is not managed by intercom", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o755)
}

func writeSkill(path, content string) error {
	b, err := os.ReadFile(path)
	if err == nil {
		if !strings.Contains(string(b), skill.Marker) {
			return fmt.Errorf("%s exists and is not managed by intercom", path)
		}
		if string(b) == content {
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// CodexBlock renders intercom's managed block for Codex's config.toml.
func CodexBlock(bin string) string {
	return codexBlock(bin, "mcp")
}

func codexBlock(bin, mode string) string {
	var b strings.Builder
	b.WriteString(codexBegin + "\n")
	if mode == "mcp" {
		fmt.Fprintf(&b, "[mcp_servers.intercom]\ncommand = %q\nargs = [\"mcp\", \"--agent\", \"codex\"]\ntool_timeout_sec = 660\n\n", bin)
		for _, t := range Tools {
			fmt.Fprintf(&b, "[mcp_servers.intercom.tools.%s]\napproval_mode = \"approve\"\n\n", t)
		}
	}
	for _, ev := range CodexEvents {
		fmt.Fprintf(&b, "[[hooks.%s]]\n[[hooks.%s.hooks]]\ntype = \"command\"\ncommand = %q\n", ev, ev, shellQuote(bin)+" hook codex "+ev)
		if ev == "UserPromptSubmit" {
			fmt.Fprintf(&b, "timeout = %d\n", hookTimeout(ev)) // $switch forwarding waits for the target
		}
		b.WriteString("\n")
	}
	b.WriteString(codexEnd + "\n")
	return b.String()
}

func installCodex(bin, mode string) error {
	path := filepath.Join(codexHome(), "config.toml")
	cur, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	user := string(cur)
	before, after := user, ""
	if start := strings.Index(user, codexBegin); start >= 0 {
		end := strings.Index(user[start:], codexEnd+"\n")
		if end < 0 {
			return fmt.Errorf("%s contains an incomplete intercom managed block", path)
		}
		before, after = user[:start], user[start+end+len(codexEnd)+1:]
	} else if before != "" {
		before = strings.TrimRight(before, "\n") + "\n\n"
	}
	// Codex rewrites config.toml (e.g. when hooks are trusted) and drops our
	// marker comments, leaving intercom's own entries unmarked: adopt them.
	before, after = stripIntercomTables(before), stripIntercomTables(after)
	if strings.Contains(before+after, "[mcp_servers.intercom]") {
		return fmt.Errorf("%s already defines [mcp_servers.intercom] outside intercom's managed block; remove it and rerun", path)
	}
	next := before + codexBlock(bin, mode) + after
	if next == user {
		return nil
	}
	if len(cur) > 0 {
		if err := os.WriteFile(path+".intercom-backup", cur, 0o600); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(next), 0o600)
}

func opencodeDir() string {
	if d := os.Getenv("OPENCODE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(home(), ".config", "opencode")
}

// readJSON reads a JSON object file (missing = empty) and backs it up.
func readJSON(path string) (map[string]any, error) {
	m, err := parseJSONFile(path)
	if err != nil {
		return nil, err
	}
	if b, err := os.ReadFile(path); err == nil {
		_ = os.WriteFile(path+".intercom-backup", b, 0o600)
	}
	return m, nil
}

// parseJSONFile reads a JSON object without touching the file. A missing file is empty.
func parseJSONFile(path string) (map[string]any, error) {
	m := map[string]any{}
	b, err := os.ReadFile(path)
	if err != nil {
		return m, nil
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s is not plain JSON (comments aren't supported here): %w", path, err)
	}
	return m, nil
}

func writeJSON(path string, m map[string]any) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// installGemini merges intercom's hooks and MCP server into ~/.gemini/settings.json.
func installGemini(bin string) error {
	path := filepath.Join(home(), ".gemini", "settings.json")
	s, err := readJSON(path)
	if err != nil {
		return err
	}
	hc, _ := s["hooksConfig"].(map[string]any)
	if hc == nil {
		hc = map[string]any{}
	}
	hc["enabled"] = true // Gemini runs no hooks unless this is set
	s["hooksConfig"] = hc
	hooks, _ := s["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	for _, ev := range GeminiEvents {
		groups, _ := hooks[ev].([]any)
		groups = withoutIntercom(groups)
		groups = append(groups, map[string]any{"hooks": []any{map[string]any{
			"type": "command", "command": fmt.Sprintf("%s hook gemini %s", shellQuote(bin), ev), "timeout": 10000,
		}}})
		hooks[ev] = groups
	}
	s["hooks"] = hooks
	servers, _ := s["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	servers["intercom"] = map[string]any{"command": bin, "args": []any{"mcp", "--agent", "gemini"}, "timeout": 660000, "trust": true}
	s["mcpServers"] = servers
	return writeJSON(path, s)
}

func installOpencodeLauncher(bin string) error {
	dir := filepath.Join(home(), ".local", "bin")
	_ = os.MkdirAll(dir, 0o755)
	body := fmt.Sprintf("#!/bin/sh\n# OpenCode with its server attached to intercom. Installed by intercom setup.\nexec %s launch opencode \"$@\"\n", shellQuote(bin))
	return os.WriteFile(filepath.Join(dir, "ic-opencode"), []byte(body), 0o755)
}

func installOpencodeMCP(bin string) error {
	path := filepath.Join(opencodeDir(), "opencode.json")
	s, err := readJSON(path)
	if err != nil {
		return err
	}
	if _, ok := s["$schema"]; !ok {
		s["$schema"] = "https://opencode.ai/config.json"
	}
	mcp, _ := s["mcp"].(map[string]any)
	if mcp == nil {
		mcp = map[string]any{}
	}
	mcp["intercom"] = map[string]any{"type": "local", "command": []any{bin, "mcp", "--agent", "opencode"}, "enabled": true}
	s["mcp"] = mcp
	return writeJSON(path, s)
}

// Doctor runs `intercom doctor`.
func Doctor(args []string) int {
	bad := 0
	check := func(ok bool, what, fix string) {
		if ok {
			fmt.Println("ok   ", what)
			return
		}
		bad++
		fmt.Println("FAIL ", what)
		if fix != "" {
			fmt.Println("      →", fix)
		}
	}
	warn := func(what string) { fmt.Println("warn ", what) }

	resp, err := sockapi.Call(sockapi.Request{Op: sockapi.OpWhoami}, 3*time.Second)
	check(err == nil, "daemon running", "run `intercom setup` (or `intercom daemon`)")
	if err == nil {
		fmt.Println("      this device:", resp.Address)
		check(resp.HubState == "connected" || resp.HubState == "not signed in", "hub: "+resp.HubState, "run `intercom login`")
		if resp.HubState == "not signed in" {
			warn("not signed in: only sessions on this machine can be reached")
		}
	}
	if runtime.GOOS == "linux" {
		out, _ := exec.Command("loginctl", "show-user", os.Getenv("USER"), "-p", "Linger").Output()
		check(strings.Contains(string(out), "yes"), "systemd lingering (daemon survives logout)", "loginctl enable-linger $USER")
	}
	pol := (&policy.Loader{Path: config.PolicyPath()}).Get()
	check(pol.ParseError == "", "policy file parses", config.PolicyPath()+": "+pol.ParseError)
	if !pol.Receive {
		warn("policy receive = false: this device accepts no messages")
	}

	cfg, cfgErr := config.Load()
	check(cfgErr == nil, "config.toml parses", config.ConfigPath())
	if cfgErr != nil {
		cfg = &config.Config{}
	}
	for _, agent := range []string{"claude", "codex", "gemini", "opencode"} {
		mode := cfg.InterfaceFor(agent)
		fmt.Printf("      %s interface: %s\n", agent, mode)
		if mode != "cli" {
			continue
		}
		fix := "run `intercom setup`"
		check(validateInterface(agent, mode) == nil, agent+" CLI interface supported", "run `intercom interface mcp "+agent+"`")
		b, err := os.ReadFile(skillPath(agent))
		check(err == nil && string(b) == skill.CLIContent, agent+" CLI skill", fix)
		check(pointsToBinary(intercomLinkPath(), binPath()), "~/.local/bin/intercom link", fix)
		if agent == "claude" {
			settings, err := readSettingsJSON(claudeSettingsPath())
			_, allow := allowList(settings)
			check(err == nil && slices.Contains(allow, any(claudeAgentRule)), "Claude permission "+claudeAgentRule, fix)
			_, err = os.Lstat(claudeLauncherPath())
			check(os.IsNotExist(err), "ic-claude launcher removed", fix)
			warn("idle Claude channel push is off in CLI mode; delivery uses the stop hook or tmux")
		}
	}

	if _, err := exec.LookPath("claude"); err == nil {
		b, _ := os.ReadFile(filepath.Join(home(), ".claude", "settings.json"))
		for _, ev := range ClaudeEvents {
			check(strings.Contains(string(b), "hook claude "+ev), "Claude hook "+ev, "run `intercom setup`")
		}
		if cfg.InterfaceFor("claude") == "mcp" {
			out, _ := exec.Command("claude", "mcp", "get", "intercom").CombinedOutput()
			check(strings.Contains(string(out), "mcp"), "Claude MCP server 'intercom'", "run `intercom setup`")
			_, lerr := os.Stat(filepath.Join(home(), ".local", "bin", "ic-claude"))
			check(lerr == nil, "ic-claude launcher", "run `intercom setup`")
		}
		if v, err := exec.Command("claude", "--version").Output(); err == nil {
			fmt.Println("      claude", strings.TrimSpace(string(v)))
		}
	} else {
		warn("claude not on PATH")
	}
	if _, err := exec.LookPath("codex"); err == nil {
		b, _ := os.ReadFile(filepath.Join(codexHome(), "config.toml"))
		s := string(b)
		if cfg.InterfaceFor("codex") == "cli" {
			check(strings.Contains(s, codexBegin) && !strings.Contains(s, "[mcp_servers.intercom]"), "Codex hooks with MCP disabled", "run `intercom setup`")
		} else {
			check(strings.Contains(s, codexBegin), "Codex hooks and MCP server", "run `intercom setup`")
		}
		check(strings.Contains(s, ":stop:") && strings.Contains(s, "trusted_hash"), "Codex hooks trusted",
			"start Codex once and choose \"Trust all\" at \"Hooks need review\"")
		if v, err := exec.Command("codex", "--version").Output(); err == nil {
			fmt.Println("      ", strings.TrimSpace(string(v)))
		}
	} else {
		warn("codex not on PATH")
	}
	if _, err := exec.LookPath("gemini"); err == nil {
		b, _ := os.ReadFile(filepath.Join(home(), ".gemini", "settings.json"))
		g := string(b)
		check(strings.Contains(g, "hook gemini AfterAgent") && strings.Contains(g, `"intercom"`), "Gemini CLI hooks and MCP server", "run `intercom setup`")
	}
	if hasAgy() {
		check(agyConfigured(), "Antigravity CLI hooks and MCP server", "run `intercom setup`")
	}
	if _, err := exec.LookPath("opencode"); err == nil {
		_, perr := os.Stat(filepath.Join(home(), ".local", "bin", "ic-opencode"))
		check(perr == nil, "ic-opencode launcher", "run `intercom setup`")
		b, _ := os.ReadFile(filepath.Join(opencodeDir(), "opencode.json"))
		check(strings.Contains(string(b), `"intercom"`), "OpenCode MCP server 'intercom'", "run `intercom setup`")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		warn("tmux not installed (optional fallback adapter)")
	}
	visibleNow := 0
	if err == nil {
		if r, err := sockapi.Call(sockapi.Request{Op: sockapi.OpSessions}, 8*time.Second); err == nil {
			visibleNow = len(r.Visible)
			fmt.Printf("      %d sessions visible\n", len(r.Sessions))
			for _, s := range r.Sessions {
				fmt.Printf("        %s/%s  %s  %s  [%s]\n", s.Machine, s.Name, s.Agent, s.State, strings.Join(s.Adapters, ","))
			}
		}
	}
	cj, _ := os.ReadFile(filepath.Join(home(), ".claude.json"))
	for _, l := range visibleChecks(pol, tmuxVersionOutput(), cj, visibleNow) {
		fmt.Printf("%-5s %s\n", l.level, l.text)
	}
	if bad > 0 {
		return 1
	}
	return 0
}

// stripIntercomTables removes unmarked TOML tables that are intercom's own:
// [mcp_servers.intercom] running `intercom … mcp`, its tools tables, and hook
// entries running `intercom hook codex …` (with their now-empty group header).
// Everything else is kept as written.
func stripIntercomTables(text string) string {
	type sec struct{ header, body string }
	var secs []sec
	cur := sec{}
	for _, line := range strings.SplitAfter(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "[") {
			secs = append(secs, cur)
			cur = sec{header: line}
			continue
		}
		cur.body += line
	}
	secs = append(secs, cur)
	ours := func(s sec) bool {
		h := strings.TrimSpace(s.header)
		switch {
		case h == "[mcp_servers.intercom]":
			return strings.Contains(s.body, "intercom") && strings.Contains(s.body, `"mcp"`)
		case strings.HasPrefix(h, "[mcp_servers.intercom.tools."):
			return true
		case strings.HasPrefix(h, "[[hooks.") && strings.HasSuffix(h, ".hooks]]"):
			return strings.Contains(s.body, " hook codex ")
		}
		return false
	}
	drop := make([]bool, len(secs))
	for i, s := range secs {
		drop[i] = ours(s)
	}
	// A hook group header ([[hooks.X]]) left with no hook entries goes too.
	for i, s := range secs {
		h := strings.TrimSpace(s.header)
		if !strings.HasPrefix(h, "[[hooks.") || strings.HasSuffix(h, ".hooks]]") || strings.TrimSpace(s.body) != "" {
			continue
		}
		inner, kept := strings.TrimSuffix(h, "]]")+".hooks]]", false
		for j := i + 1; j < len(secs) && strings.TrimSpace(secs[j].header) == inner; j++ {
			if !drop[j] {
				kept = true
			}
			if j == i+1 && drop[j] && !kept {
				drop[i] = true
			}
		}
		if kept {
			drop[i] = false
		}
	}
	var b strings.Builder
	for i, s := range secs {
		if !drop[i] {
			b.WriteString(s.header + s.body)
		}
	}
	return b.String()
}

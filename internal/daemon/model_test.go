package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func withKeyFile(t *testing.T, body string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("EXPLABS_API_KEY", "")
	if body != "" {
		dir := filepath.Join(home, ".config", "explabs")
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, ".env"), []byte(body), 0o600)
	}
}

func TestModelEnvReadsKeyFile(t *testing.T) {
	withKeyFile(t, "# comment\nexport EXPLABS_API_KEY='sk-test-123'\nOTHER=x\n")
	m, err := resolveModel("glm")
	if err != nil || m.ID != "glm-5.3-uncensored" {
		t.Fatalf("%+v %v", m, err)
	}
	env, err := m.env("codex")
	if err != nil || !contains(env, "EXPLABS_API_KEY=sk-test-123") {
		t.Fatalf("codex env %v %v", env, err)
	}
	env, _ = m.env("claude")
	for _, want := range []string{"ANTHROPIC_API_KEY=sk-test-123", "ANTHROPIC_BASE_URL=https://api.experientiallabs.ai"} {
		if !contains(env, want) {
			t.Errorf("claude env missing %q: %v", want, env)
		}
	}
	if _, err := resolveModel("gpt-9"); err == nil {
		t.Fatal("unknown model must fail")
	}
}

func TestModelMissingKey(t *testing.T) {
	withKeyFile(t, "")
	m, _ := resolveModel("glm")
	if _, err := m.env("codex"); err == nil || !strings.Contains(err.Error(), "EXPLABS_API_KEY") {
		t.Fatalf("want missing key error, got %v", err)
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Headless runs on GLM keep intercom's permission flags (never the launcher's bypass).
func TestHeadlessCommandWithModel(t *testing.T) {
	withKeyFile(t, "EXPLABS_API_KEY=sk-test-123\n")
	perm, _ := permissionArgs("codex", "default")
	h, err := headlessCommand(&Session{SessionID: "t1", Agent: "codex", Model: "glm"}, false, perm, "hi")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(h.cmd.Args, " ")
	for _, want := range []string{`model_provider="explabs"`, "-m glm-5.3-uncensored", "-s read-only", "wire_api=\"responses\""} {
		if !strings.Contains(args, want) {
			t.Errorf("codex args missing %q: %s", want, args)
		}
	}
	if strings.Contains(args, "dangerously") || strings.Contains(args, "sk-test") {
		t.Errorf("no bypass and no key in args: %s", args)
	}
	if !contains(h.env, "EXPLABS_API_KEY=sk-test-123") {
		t.Errorf("env %v", h.env)
	}
	perm, _ = permissionArgs("claude", "default")
	h, _ = headlessCommand(&Session{SessionID: "t2", Agent: "claude", Model: "glm"}, true, perm, "hi")
	args = strings.Join(h.cmd.Args, " ")
	if !strings.Contains(args, "--model glm-5.3-uncensored") || !strings.Contains(args, "--permission-mode default") || strings.Contains(args, "skip-permissions") {
		t.Errorf("claude args: %s", args)
	}
}

func TestSpawnWithModel(t *testing.T) {
	withKeyFile(t, "EXPLABS_API_KEY=sk-test-123\n")
	d, f := newTestDaemon(t)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writePolicy(t, "spawn_roots = [\""+root+"\"]\n")
	r := d.handle(sockapi.Request{Op: sockapi.OpSend, Prompt: "x", Spawn: &protocol.Spawn{Agent: "codex", Cwd: root, Model: "glm"}})
	if !r.OK || status(d, r.Message.ID).Failure != nil {
		t.Fatalf("%+v %+v", r, status(d, r.Message.ID))
	}
	d.mu.Lock()
	d.deliverAll()
	var se *Session
	for _, s := range d.sessions {
		if s.Origin == "spawned" {
			se = s
		}
	}
	d.mu.Unlock()
	if se == nil || se.Model != "glm" || len(f.headless) != 1 {
		t.Fatalf("session %+v headless %v", se, f.headless)
	}
	// unknown model and wrong agent fail before anything starts
	for _, sp := range []protocol.Spawn{{Agent: "codex", Cwd: root, Model: "gpt-9"}, {Agent: "opencode", Cwd: root, Model: "glm"}} {
		r := d.handle(sockapi.Request{Op: sockapi.OpSend, Prompt: "x", Spawn: &sp})
		if fl := status(d, r.Message.ID).Failure; fl == nil || fl.Reason != protocol.SpawnFailed {
			t.Errorf("%+v: %+v", sp, fl)
		}
	}
}

// Visible GLM spawns: the key goes through a 0600 file read by the wrapper, never argv.
func TestVisibleSpawnWithModelKeepsKeyOutOfArgv(t *testing.T) {
	withKeyFile(t, "EXPLABS_API_KEY=sk-test-123\n")
	d, ft, root := visibleSetup(t)
	r := d.handle(sockapi.Request{Op: sockapi.OpSend, Prompt: "x", Spawn: &protocol.Spawn{Agent: "claude", Cwd: root, Visible: true, Model: "glm"}})
	if !r.OK || len(ft.launched) != 1 {
		t.Fatalf("%+v %v", r, ft.launched)
	}
	l := ft.launched[0]
	argv := strings.Join(l.argv, " ")
	if strings.Contains(argv, "sk-test") || !strings.Contains(argv, "--model glm-5.3-uncensored") || !strings.Contains(argv, "--permission-mode dontAsk") {
		t.Fatalf("argv: %s", argv)
	}
	if !contains(l.env, "ANTHROPIC_API_KEY=sk-test-123") {
		t.Fatalf("launch env %v", l.env)
	}
}

package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

type fakeTmux struct {
	launched []tmuxLaunch
	killed   []string
	dead     map[string]bool
	capture  string
	failNext error
	onLaunch func()
}

func (f *fakeTmux) available() error { return nil }
func (f *fakeTmux) launch(l tmuxLaunch) (string, string, int, error) {
	if f.onLaunch != nil {
		f.onLaunch()
	}
	if f.failNext != nil {
		err := f.failNext
		f.failNext = nil
		return "", "", 0, err
	}
	f.launched = append(f.launched, l)
	return "/tmp/tmux-test/intercom", "%" + string(rune('0'+len(f.launched))), 4000 + len(f.launched), nil
}
func (f *fakeTmux) captureTail(socket, pane string) string { return f.capture }
func (f *fakeTmux) kill(socket, pane, name string) {
	f.killed = append(f.killed, socket+"|"+pane+"|"+name)
}
func (f *fakeTmux) paneAlive(socket, pane string) bool { return !f.dead[pane] }

func visibleSetup(t *testing.T) (*Daemon, *fakeTmux, string) {
	t.Helper()
	d, _ := newTestDaemon(t)
	ft := &fakeTmux{dead: map[string]bool{}}
	d.tmux = ft
	d.lookPath = func(string) (string, error) { return "/usr/local/bin/agent", nil }
	d.ancestors = func(pid int) []int { return []int{pid} }
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	writePolicy(t, "spawn_roots = [\""+root+"\"]\n")
	return d, ft, root
}

func writePolicy(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.Getenv("INTERCOM_HOME"), "policy.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond) // distinct mtime for the policy loader
}

func spawnVisible(t *testing.T, d *Daemon, agent, cwd string) (*sockapi.Response, *Session) {
	t.Helper()
	r := d.handle(sockapi.Request{Op: sockapi.OpSend, Prompt: "review it", Spawn: &protocol.Spawn{Agent: agent, Cwd: cwd, Visible: true}})
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, se := range d.sessions {
		if se.Visible {
			return r, se
		}
	}
	return r, nil
}

func hook(d *Daemon, agent, ev, sid string, pid int, token string, extra map[string]any) *sockapi.Response {
	p := map[string]any{"session_id": sid, "cwd": "/tmp/" + sid}
	for k, v := range extra {
		p[k] = v
	}
	b, _ := json.Marshal(p)
	return d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: agent, Event: ev, Payload: b, Caller: sockapi.Caller{AgentPID: pid, SpawnToken: token}})
}

func TestVisibleSpawnLaunchAndTokenJoin(t *testing.T) {
	d, ft, root := visibleSetup(t)
	r, se := spawnVisible(t, d, "claude", root)
	if !r.OK || se == nil {
		t.Fatalf("send: %+v", r)
	}
	id := r.Message.ID
	if se.State != StateStarting || se.InFlight != id || se.SpawnToken == "" || se.TmuxPane == "" || se.TmuxPanePID == 0 {
		t.Fatalf("session after launch: %+v", se)
	}
	if st := status(d, id); st.Status != protocol.StAtDevice {
		t.Fatalf("not delivered before the join: %s", st.Status)
	}
	l := ft.launched[0]
	argv := strings.Join(l.argv, " ")
	for _, want := range []string{"--session-id " + se.SessionID, "--permission-mode dontAsk", "INTERCOM_SPAWN=" + se.SpawnToken, "-u INTERCOM_RUN"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv missing %q: %s", want, argv)
		}
	}
	if !strings.Contains(l.prompt, "review it") || l.cwd != root || !strings.HasPrefix(l.name, "ic-") {
		t.Errorf("launch: %+v", l)
	}
	// SessionStart from the agent with the token joins; it must not reset the slot.
	hook(d, "claude", "SessionStart", se.SessionID, 777, se.SpawnToken, map[string]any{"source": "startup"})
	d.mu.Lock()
	got := *d.sessions[se.SessionID]
	d.mu.Unlock()
	if got.State != StateBusy || got.InFlight != id || got.AgentPID != 777 {
		t.Fatalf("after join: %+v", got)
	}
	if st := status(d, id); st.Status != protocol.StDelivered {
		t.Fatalf("join is the hand-over: %s", st.Status)
	}
	hook(d, "claude", "UserPromptSubmit", se.SessionID, 777, se.SpawnToken, nil)
	hook(d, "claude", "Stop", se.SessionID, 777, se.SpawnToken, map[string]any{"last_assistant_message": "LGTM"})
	if st := status(d, id); st.Status != protocol.StReplied || !strings.Contains(st.Reply, "LGTM") {
		t.Fatalf("reply: %+v", st)
	}
	if st := status(d, id); !strings.Contains(st.Attach, "intercom attach "+got.Name) {
		t.Errorf("attach hint: %q", st.Attach)
	}
}

// A nested agent started from the visible session inherits the token; after the
// join it must not attach to the visible session.
func TestNestedAgentWithTokenDoesNotJoin(t *testing.T) {
	d, _, root := visibleSetup(t)
	_, se := spawnVisible(t, d, "claude", root)
	hook(d, "claude", "SessionStart", se.SessionID, 777, se.SpawnToken, nil)
	hook(d, "claude", "SessionStart", "nested-1", 888, se.SpawnToken, nil)
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := d.sessions["nested-1"]; n == nil || n.Visible || n.SessionID == se.SessionID {
		t.Fatalf("nested: %+v", n)
	}
	if d.sessions[se.SessionID].AgentPID != 777 {
		t.Fatal("visible session was taken over")
	}
}

// Codex hooks run in its shared app-server: no token, no pane ancestry. The
// first user message in the transcript carries the message id (S7).
func TestCodexJoinByMessageID(t *testing.T) {
	d, _, root := visibleSetup(t)
	d.ancestors = func(int) []int { return []int{1} }
	r, se := spawnVisible(t, d, "codex", root)
	oldID := se.SessionID
	if !strings.HasPrefix(oldID, "pending-") {
		t.Fatalf("codex id should be provisional: %s", oldID)
	}
	tr := filepath.Join(t.TempDir(), "rollout.jsonl")
	_ = os.WriteFile(tr, []byte(`{"type":"session_meta"}`+"\n"+`{"type":"response_item","payload":{"content":[{"text":"<intercom-message id=\"`+r.Message.ID+`\" from=\"x\">"}]}}`+"\n"), 0o600)
	hook(d, "codex", "UserPromptSubmit", "thread-9", 555, "", map[string]any{"cwd": root, "transcript_path": tr})
	d.mu.Lock()
	j := d.sessions["thread-9"]
	_, stale := d.sessions[oldID]
	d.mu.Unlock()
	if j == nil || !j.Visible || j.State != StateBusy || !j.TurnStarted || stale {
		t.Fatalf("joined=%+v stale=%v", j, stale)
	}
	if st := status(d, r.Message.ID); st.Status != protocol.StDelivered {
		t.Fatalf("status %s", st.Status)
	}
	// The visible session keeps its tmux pane even though Codex hooks report no $TMUX.
	if j.TmuxPane == "" {
		t.Fatal("tmux pane lost on join")
	}
}

func TestJoinByPanePID(t *testing.T) {
	d, _, root := visibleSetup(t)
	_, se := spawnVisible(t, d, "claude", root)
	d.ancestors = func(pid int) []int { return []int{pid, se.TmuxPanePID, 1} }
	hook(d, "claude", "SessionStart", se.SessionID, 999, "", nil)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessions[se.SessionID].State != StateBusy {
		t.Fatalf("%+v", d.sessions[se.SessionID])
	}
}

func TestVisibleDeadlineExpiry(t *testing.T) {
	d, ft, root := visibleSetup(t)
	ft.capture = "Do you trust this folder?"
	r, se := spawnVisible(t, d, "claude", root)
	d.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	d.mu.Lock()
	d.maintain()
	d.mu.Unlock()
	st := status(d, r.Message.ID)
	if st.Status != protocol.StFailed || st.Failure.Reason != protocol.SpawnFailed ||
		!strings.Contains(st.Failure.Detail, "agent did not register") || !strings.Contains(st.Failure.Detail, "trust this folder") {
		t.Fatalf("%+v %+v", st, st.Failure)
	}
	if len(ft.killed) != 1 || !strings.Contains(ft.killed[0], se.TmuxPane) {
		t.Fatalf("killed %v", ft.killed)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessions[se.SessionID].State != StateForgotten {
		t.Fatal("not forgotten")
	}
}

func TestVisibleRefusals(t *testing.T) {
	d, _, root := visibleSetup(t)
	cases := []struct {
		spawn  protocol.Spawn
		to     string
		policy string
		reason string
	}{
		{protocol.Spawn{Agent: "claude", Cwd: root, Visible: true}, "legion", "", protocol.RejectedByPolicy},
		{protocol.Spawn{Agent: "opencode", Cwd: root, Visible: true}, "", "", protocol.SpawnFailed},
		{protocol.Spawn{Agent: "gemini", Cwd: root, Visible: true}, "", "", protocol.SpawnFailed},
		{protocol.Spawn{Agent: "claude", Cwd: "/", Visible: true}, "", "", protocol.RejectedByPolicy},
		{protocol.Spawn{Agent: "claude", Cwd: root, Visible: true}, "", "headless_permission_mode = \"edits\"\n", protocol.RejectedByPolicy},
		{protocol.Spawn{Agent: "claude", Cwd: root, Visible: true}, "", "max_visible = 0\n", protocol.RejectedByPolicy},
	}
	for i, c := range cases {
		writePolicy(t, "spawn_roots = [\""+root+"\"]\n"+c.policy)
		r := d.handle(sockapi.Request{Op: sockapi.OpSend, To: c.to, Prompt: "x", Spawn: &c.spawn})
		reason := r.Code
		if r.OK {
			reason = status(d, r.Message.ID).Failure.Reason
		}
		if reason != c.reason {
			t.Errorf("case %d: got %q (%+v) want %s", i, reason, r, c.reason)
		}
	}
	// A transport-delivered visible spawn is refused by the receiver (D24).
	env := &protocol.Envelope{V: 1, ID: protocol.NewID(), Kind: protocol.KindPrompt, TTLS: 3600, Body: "x",
		From: protocol.Party{Machine: "legion"}, To: protocol.Party{Machine: "air"}, Spawn: &protocol.Spawn{Agent: "claude", Cwd: root, Visible: true}}
	d.mu.Lock()
	f := d.acceptInbound(env, true)
	d.mu.Unlock()
	if f == nil || f.Reason != protocol.RejectedByPolicy {
		t.Fatalf("hub visible spawn: %+v", f)
	}
}

func TestMaxVisibleCountsStarting(t *testing.T) {
	d, _, root := visibleSetup(t)
	writePolicy(t, "spawn_roots = [\""+root+"\"]\nmax_visible = 1\n")
	if r, _ := spawnVisible(t, d, "claude", root); !r.OK || status(d, r.Message.ID).Failure != nil {
		t.Fatalf("first: %+v", r)
	}
	r := d.handle(sockapi.Request{Op: sockapi.OpSend, Prompt: "x", Spawn: &protocol.Spawn{Agent: "codex", Cwd: root, Visible: true}})
	if f := status(d, r.Message.ID).Failure; f == nil || f.Detail != "max_visible" {
		t.Fatalf("second: %+v", f)
	}
}

func TestLaunchFailureFailsAndForgets(t *testing.T) {
	d, ft, root := visibleSetup(t)
	ft.failNext = os.ErrPermission
	r, _ := spawnVisible(t, d, "claude", root)
	if f := status(d, r.Message.ID).Failure; f == nil || f.Reason != protocol.SpawnFailed {
		t.Fatalf("%+v", f)
	}
}

func TestForgetVisibleKillsPane(t *testing.T) {
	d, ft, root := visibleSetup(t)
	_, se := spawnVisible(t, d, "claude", root)
	hook(d, "claude", "SessionStart", se.SessionID, 777, se.SpawnToken, nil)
	pane := se.TmuxPane
	d.handle(sockapi.Request{Op: sockapi.OpForget, Name: se.Name})
	if len(ft.killed) != 1 || !strings.Contains(ft.killed[0], pane) {
		t.Fatalf("killed %v", ft.killed)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.sessions[se.SessionID]; s.State != StateForgotten || s.TmuxPane != "" || s.Visible {
		t.Fatalf("%+v", s)
	}
}

// The agent exiting normally: remain-on-exit keeps the pane, so it is killed.
func TestVisibleExitKillsRetainedPane(t *testing.T) {
	d, ft, root := visibleSetup(t)
	_, se := spawnVisible(t, d, "claude", root)
	hook(d, "claude", "SessionStart", se.SessionID, 777, se.SpawnToken, nil)
	hook(d, "claude", "SessionEnd", se.SessionID, 777, se.SpawnToken, nil)
	if len(ft.killed) != 1 {
		t.Fatalf("killed %v", ft.killed)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.sessions[se.SessionID]; s.Visible || s.TmuxPane != "" || s.State != StateDormant {
		t.Fatalf("%+v", s)
	}
}

// /clear in a visible pane: the new conversation takes over the pane.
func TestClearRebindCarriesVisible(t *testing.T) {
	d, ft, root := visibleSetup(t)
	_, se := spawnVisible(t, d, "claude", root)
	hook(d, "claude", "SessionStart", se.SessionID, 777, se.SpawnToken, nil)
	hook(d, "claude", "SessionStart", "after-clear", 777, se.SpawnToken, map[string]any{"source": "clear"})
	d.mu.Lock()
	defer d.mu.Unlock()
	n, old := d.sessions["after-clear"], d.sessions[se.SessionID]
	if n == nil || !n.Visible || n.TmuxPane == "" || old.Visible || old.TmuxPane != "" || len(ft.killed) != 0 {
		t.Fatalf("new=%+v old=%+v killed=%v", n, old, ft.killed)
	}
}

func TestRestartWithStartingSession(t *testing.T) {
	d, ft, root := visibleSetup(t)
	r, se := spawnVisible(t, d, "claude", root)
	ft.dead[se.TmuxPane] = true
	d.mu.Lock()
	d.reconcileOnStart()
	d.mu.Unlock()
	if f := status(d, r.Message.ID).Failure; f == nil || f.Reason != protocol.SpawnFailed {
		t.Fatalf("dead pane at restart: %+v", f)
	}
}

func TestAttachInfo(t *testing.T) {
	d, _, root := visibleSetup(t)
	r, se := spawnVisible(t, d, "claude", root)
	resp := d.handle(sockapi.Request{Op: sockapi.OpSessions, Name: se.Name})
	if resp.Local == nil || resp.Local.TmuxPane != se.TmuxPane || resp.Local.InFlight != r.Message.ID || resp.Local.State != StateStarting {
		t.Fatalf("%+v", resp.Local)
	}
}

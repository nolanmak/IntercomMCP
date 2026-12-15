package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

type fakeAgents struct {
	mu       sync.Mutex
	queued   map[string][]string // codex session id -> texts
	headless []string
}

func newTestDaemon(t *testing.T) (*Daemon, *fakeAgents) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("INTERCOM_HOME", home)
	cfg := &config.Config{Machine: "air", Login: "local"}
	d, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeAgents{queued: map[string][]string{}}
	d.runCodexQueue = func(home, id, text string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.queued[id] = append(f.queued[id], text)
		return nil
	}
	d.runTmux = func(socket, pane, text string) error { return nil }
	d.startHeadless = func(d *Daemon, se *Session, m *Msg, spawn *protocol.Spawn) error {
		f.mu.Lock()
		f.headless = append(f.headless, se.SessionID)
		f.mu.Unlock()
		return nil
	}
	return d, f
}

func event(t *testing.T, d *Daemon, agent, ev, sid string, pid int, extra map[string]any) *sockapi.Response {
	t.Helper()
	p := map[string]any{"session_id": sid, "cwd": "/tmp/" + sid, "transcript_path": ""}
	for k, v := range extra {
		p[k] = v
	}
	b, _ := json.Marshal(p)
	return d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: agent, Event: ev, Payload: b, Caller: sockapi.Caller{AgentPID: pid}})
}

func send(t *testing.T, d *Daemon, from, to, prompt string) *sockapi.Response {
	t.Helper()
	return d.handle(sockapi.Request{Op: sockapi.OpSend, Caller: sockapi.Caller{SessionID: from}, To: to, Prompt: prompt})
}

func status(d *Daemon, id string) *sockapi.MessageView {
	return d.handle(sockapi.Request{Op: sockapi.OpStatus, ID: id}).Message
}

func setup2(t *testing.T) (*Daemon, *fakeAgents) {
	d, f := newTestDaemon(t)
	event(t, d, "claude", "SessionStart", "aaaa1111", os.Getpid(), nil)
	event(t, d, "codex", "SessionStart", "bbbb2222", os.Getpid()+100000, nil)
	return d, f
}

func TestSendDeliverAutoReply(t *testing.T) {
	d, f := setup2(t)
	r := send(t, d, "aaaa1111", "bbbb2222", "say pong")
	if !r.OK {
		t.Fatalf("send: %+v", r)
	}
	id := r.Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	if len(f.queued["bbbb2222"]) != 1 || !strings.Contains(f.queued["bbbb2222"][0], "say pong") {
		t.Fatalf("codex queue not called: %+v", f.queued)
	}
	if st := status(d, id); st.Status != protocol.StDelivered {
		t.Fatalf("want delivered, got %s", st.Status)
	}
	// The queued turn fires UserPromptSubmit then Stop (S2).
	event(t, d, "codex", "UserPromptSubmit", "bbbb2222", 0, nil)
	event(t, d, "codex", "Stop", "bbbb2222", 0, map[string]any{"last_assistant_message": "pong"})
	st := status(d, id)
	if st.Status != protocol.StReplied || !strings.Contains(st.Reply, "pong") || !strings.Contains(st.Reply, "auto-reply") {
		t.Fatalf("want auto reply, got %+v", st)
	}
	if !st.Done {
		t.Fatal("replied should be done")
	}
}

func TestExplicitReplyWins(t *testing.T) {
	d, _ := setup2(t)
	id := send(t, d, "aaaa1111", "bbbb2222", "q").Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	event(t, d, "codex", "UserPromptSubmit", "bbbb2222", 0, nil)
	r := d.handle(sockapi.Request{Op: sockapi.OpReply, Caller: sockapi.Caller{SessionID: "bbbb2222"}, Text: "explicit answer"})
	if !r.OK {
		t.Fatalf("reply: %+v", r)
	}
	event(t, d, "codex", "Stop", "bbbb2222", 0, map[string]any{"last_assistant_message": "final text"})
	if st := status(d, id); st.Reply != "explicit answer" {
		t.Fatalf("want explicit reply, got %q", st.Reply)
	}
	if r := d.handle(sockapi.Request{Op: sockapi.OpReply, Caller: sockapi.Caller{SessionID: "bbbb2222"}, ID: id, Text: "again"}); r.OK {
		t.Fatal("second reply should fail")
	}
}

func TestStopHookDeliveryWhileBusy(t *testing.T) {
	d, _ := setup2(t)
	// Claude session A is busy (no channel subscription): only stop-hook can deliver.
	event(t, d, "claude", "UserPromptSubmit", "aaaa1111", 0, nil)
	id := send(t, d, "bbbb2222", "aaaa1111", "hello claude").Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	if st := status(d, id); st.Status != protocol.StAtDevice {
		t.Fatalf("must wait while busy, got %s", st.Status)
	}
	r := event(t, d, "claude", "Stop", "aaaa1111", 0, map[string]any{"last_assistant_message": "done with human turn"})
	if r.Block == "" || !strings.Contains(r.Block, "hello claude") {
		t.Fatalf("expected block decision, got %+v", r)
	}
	if st := status(d, id); st.Status != protocol.StAtDevice {
		t.Fatalf("not committed until printed, got %s", st.Status)
	}
	d.handle(sockapi.Request{Op: sockapi.OpPrinted, ID: r.BlockID})
	if st := status(d, id); st.Status != protocol.StDelivered {
		t.Fatalf("want delivered after printed, got %s", st.Status)
	}
	// The continued turn ends with the answer; stop-hook delivery fires no UserPromptSubmit.
	event(t, d, "claude", "Stop", "aaaa1111", 0, map[string]any{"last_assistant_message": "hi codex", "stop_hook_active": true})
	if st := status(d, id); st.Status != protocol.StReplied || !strings.Contains(st.Reply, "hi codex") {
		t.Fatalf("want reply, got %+v", st)
	}
}

func TestOwnHandOverDoesNotEndItself(t *testing.T) {
	d, _ := setup2(t)
	id := send(t, d, "aaaa1111", "bbbb2222", "q").Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	// First UserPromptSubmit after hand-over is that message's turn.
	event(t, d, "codex", "UserPromptSubmit", "bbbb2222", 0, nil)
	if st := status(d, id); st.Status != protocol.StDelivered {
		t.Fatalf("got %s", st.Status)
	}
	// A second turn start without a turn end ends the in-flight message without text.
	event(t, d, "codex", "UserPromptSubmit", "bbbb2222", 0, nil)
	if st := status(d, id); st.Status != protocol.StFailed || st.Failure.Reason != protocol.TurnEndedWithoutReply {
		t.Fatalf("got %+v", st)
	}
}

func TestWouldDeadlock(t *testing.T) {
	d, _ := setup2(t)
	// A sends to B with wait (non-terminal), B handles it and tries to send back to A in the same thread.
	r := d.handle(sockapi.Request{Op: sockapi.OpSend, Caller: sockapi.Caller{SessionID: "aaaa1111"}, To: "bbbb2222", Prompt: "q", Wait: true, WaitS: 1})
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	_ = r
	event(t, d, "codex", "UserPromptSubmit", "bbbb2222", 0, nil)
	r2 := send(t, d, "bbbb2222", "aaaa1111", "question back")
	if r2.Message == nil || r2.Message.Status != protocol.StFailed || r2.Message.Failure.Reason != protocol.WouldDeadlock {
		t.Fatalf("want would_deadlock, got %+v %+v", r2, r2.Message)
	}
}

func TestHopLimit(t *testing.T) {
	d, _ := setup2(t)
	d.mu.Lock()
	se := d.sessions["bbbb2222"]
	se.InFlight, se.HandlingHops = "msg_x", 8
	d.mu.Unlock()
	r := send(t, d, "bbbb2222", "aaaa1111", "q")
	if r.OK || r.Code != protocol.HopLimit {
		t.Fatalf("want hop_limit, got %+v", r)
	}
}

func TestPolicyDenyCwd(t *testing.T) {
	d, _ := setup2(t)
	_ = os.WriteFile(config.PolicyPath(), []byte("[deny]\ncwd = [\"/tmp/bbbb2222\"]\n"), 0o600)
	r := send(t, d, "aaaa1111", "bbbb2222", "q")
	if r.Message.Status != protocol.StFailed || r.Message.Failure.Reason != protocol.RejectedByPolicy {
		t.Fatalf("want rejected_by_policy, got %+v", r.Message)
	}
}

func TestPolicyParseErrorFailsClosed(t *testing.T) {
	d, _ := setup2(t)
	_ = os.WriteFile(config.PolicyPath(), []byte("receive = maybe\n"), 0o600)
	r := send(t, d, "aaaa1111", "bbbb2222", "q")
	if r.Message.Status != protocol.StFailed || r.Message.Failure.Reason != protocol.RejectedByPolicy {
		t.Fatalf("want rejected_by_policy, got %+v", r.Message)
	}
}

func TestDormantResume(t *testing.T) {
	d, f := setup2(t)
	event(t, d, "codex", "SessionEnd", "bbbb2222", 0, nil)
	d.runCodexQueue = func(home, id, text string) error { return errors.New("no rollout found") }
	d.mu.Lock()
	if d.sessions["bbbb2222"].State != StateDormant {
		t.Fatalf("want dormant, got %s", d.sessions["bbbb2222"].State)
	}
	d.mu.Unlock()
	id := send(t, d, "aaaa1111", "bbbb2222", "wake up").Message.ID
	d.mu.Lock()
	d.deliverAll()
	se := d.sessions["bbbb2222"]
	if se.State != StateRunningHeadless || len(f.headless) != 1 {
		t.Fatalf("want headless run, state=%s runs=%v", se.State, f.headless)
	}
	// Simulate the run finishing.
	d.turnEnded(se, "awake")
	se.State = StateDormant
	d.mu.Unlock()
	if st := status(d, id); st.Status != protocol.StReplied {
		t.Fatalf("got %+v", st)
	}
}

func TestSessionEndFailsInFlight(t *testing.T) {
	d, _ := setup2(t)
	id := send(t, d, "aaaa1111", "bbbb2222", "q").Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	event(t, d, "codex", "SessionEnd", "bbbb2222", 0, nil)
	if st := status(d, id); st.Status != protocol.StFailed || st.Failure.Reason != protocol.SessionGone {
		t.Fatalf("got %+v", st)
	}
}

func TestWatchdog(t *testing.T) {
	d, _ := setup2(t)
	id := send(t, d, "aaaa1111", "bbbb2222", "q").Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.now = func() time.Time { return time.Now().Add(31 * time.Minute) }
	d.maintain()
	state := d.sessions["bbbb2222"].State
	d.mu.Unlock()
	if st := status(d, id); st.Status != protocol.StFailed || st.Failure.Reason != protocol.TurnTimeout {
		t.Fatalf("got %+v", st)
	}
	if state != StateBusy {
		t.Fatalf("watchdog must not change state, got %s", state)
	}
}

func TestClearRebindsPID(t *testing.T) {
	d, _ := setup2(t)
	pid := os.Getpid()
	event(t, d, "claude", "SessionStart", "cccc3333", pid, map[string]any{"source": "clear"})
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessions["aaaa1111"].State != StateDormant {
		t.Fatalf("old session should be dormant, got %s", d.sessions["aaaa1111"].State)
	}
	if got := d.liveByPID(pid); got == nil || got.SessionID != "cccc3333" {
		t.Fatalf("pid should map to new session")
	}
	if d.sessions["cccc3333"].Name != "aaaa1111" {
		t.Fatalf("clear should inherit name, got %s", d.sessions["cccc3333"].Name)
	}
}

func TestHeadlessHooksIgnored(t *testing.T) {
	d, _ := newTestDaemon(t)
	b, _ := json.Marshal(map[string]any{"session_id": "zzzz9999", "cwd": "/tmp/z"})
	d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "claude", Event: "SessionStart", Payload: b, Caller: sockapi.Caller{Run: "msg_1"}})
	if len(d.sessions) != 0 {
		t.Fatal("hooks inside headless runs must not register sessions")
	}
}

func TestNamesUniqueAndNormalized(t *testing.T) {
	d, _ := newTestDaemon(t)
	for _, sid := range []string{"s1", "s2"} {
		b, _ := json.Marshal(map[string]any{"session_id": sid, "cwd": "/x/My_Project.Dir"})
		d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "claude", Event: "SessionStart", Payload: b})
	}
	if d.sessions["s1"].Name != "my-project-dir" || d.sessions["s2"].Name != "my-project-dir-2" {
		t.Fatalf("got %q %q", d.sessions["s1"].Name, d.sessions["s2"].Name)
	}
}

func TestInterruptMarker(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "t.jsonl")
	now := time.Now().UTC().Format(time.RFC3339)
	_ = os.WriteFile(p, []byte(`{"type":"user","timestamp":"`+now+`","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`+"\n"), 0o600)
	found, off := scanForInterrupt(p, 0, time.Now().Add(-time.Minute).Unix())
	if !found || off == 0 {
		t.Fatalf("interrupt not found")
	}
	found, _ = scanForInterrupt(p, off, 0)
	if found {
		t.Fatal("must not re-detect from offset")
	}
}

func TestReplyTruncation(t *testing.T) {
	d, _ := setup2(t)
	id := send(t, d, "aaaa1111", "bbbb2222", "q").Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	event(t, d, "codex", "UserPromptSubmit", "bbbb2222", 0, nil)
	event(t, d, "codex", "Stop", "bbbb2222", 0, map[string]any{"last_assistant_message": strings.Repeat("x", 40000)})
	st := status(d, id)
	if len(st.Reply) > protocol.MaxBody || !strings.Contains(st.Reply, "truncated by intercom") {
		t.Fatalf("reply len %d", len(st.Reply))
	}
}

func TestOutOfOrderHooks(t *testing.T) {
	d, _ := setup2(t)
	ev := func(name string, ht int64) {
		b, _ := json.Marshal(map[string]any{"session_id": "bbbb2222", "last_assistant_message": "x"})
		d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "codex", Event: name, Payload: b, HookTime: ht})
	}
	// Turn 1: Stop's hook arrives before the (earlier-started) UserPromptSubmit hook.
	ev("Stop", 200)
	ev("UserPromptSubmit", 100)
	d.mu.Lock()
	st := d.sessions["bbbb2222"].State
	d.mu.Unlock()
	if st != StateIdle {
		t.Fatalf("stale UserPromptSubmit must not leave the session busy, got %s", st)
	}
	// Turn 2 in order.
	ev("UserPromptSubmit", 300)
	ev("Stop", 400)
	d.mu.Lock()
	st = d.sessions["bbbb2222"].State
	d.mu.Unlock()
	if st != StateIdle {
		t.Fatalf("got %s", st)
	}
}

func TestDormantCodexTriesQueueFirst(t *testing.T) {
	d, f := setup2(t)
	event(t, d, "codex", "SessionEnd", "bbbb2222", 0, nil)
	send(t, d, "aaaa1111", "bbbb2222", "still there?")
	d.mu.Lock()
	d.deliverAll()
	st := d.sessions["bbbb2222"].State
	d.mu.Unlock()
	if len(f.queued["bbbb2222"]) != 1 || len(f.headless) != 0 || st != StateBusy {
		t.Fatalf("queued=%d headless=%d state=%s", len(f.queued["bbbb2222"]), len(f.headless), st)
	}
}

// The same hook registered twice (user and project settings) fires two turn
// starts microseconds apart, sometimes out of order. The second is not a new
// turn and must not end the message's turn without a reply.
func TestDuplicateTurnStartIgnored(t *testing.T) {
	d, _ := setup2(t)
	id := send(t, d, "aaaa1111", "bbbb2222", "say hi").Message.ID
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	start := func(ht int64) {
		b, _ := json.Marshal(map[string]any{"session_id": "bbbb2222", "cwd": "/tmp/bbbb2222"})
		d.handle(sockapi.Request{Op: sockapi.OpSessionEvent, Agent: "codex", Event: "UserPromptSubmit", Payload: b, HookTime: ht})
	}
	t0 := time.Now().UnixNano()
	start(t0 + 10_000)
	start(t0) // the duplicate, arriving second with an earlier hook_time
	event(t, d, "codex", "Stop", "bbbb2222", 0, map[string]any{"last_assistant_message": "hi"})
	if st := status(d, id); st.Status != protocol.StReplied || !strings.Contains(st.Reply, "hi") {
		t.Fatalf("got %+v", st)
	}
}

func TestAgentCallerResolution(t *testing.T) {
	d, _ := setup2(t)
	a, b := d.sessions["aaaa1111"], d.sessions["bbbb2222"]
	a.AgentPID, b.AgentPID = 42, 42
	for _, c := range []sockapi.Caller{{}, {AgentPID: 42}, {SessionID: "missing", AgentPID: 42}} {
		c.Strict = true
		r := d.handle(sockapi.Request{Op: sockapi.OpSessions, Caller: c})
		if r.OK || r.Code != "no_session" {
			t.Fatalf("want unresolved for %+v, got %+v", c, r)
		}
	}
	b.State, b.SpawnToken = StateStarting, "spawn"
	r := d.handle(sockapi.Request{Op: sockapi.OpWhoami, Caller: sockapi.Caller{
		Strict: true, SpawnToken: "spawn", SessionID: a.SessionID, AgentPID: 42,
	}})
	if !r.OK || r.SessionID != b.SessionID {
		t.Fatalf("want spawn to take precedence, got %+v", r)
	}
}

func TestAgentSendWouldDeadlock(t *testing.T) {
	d, _ := setup2(t)
	d.handle(sockapi.Request{Op: sockapi.OpSend, Caller: sockapi.Caller{SessionID: "aaaa1111"},
		To: "bbbb2222", Prompt: "q", Wait: true, WaitS: 1})
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	event(t, d, "codex", "UserPromptSubmit", "bbbb2222", 0, nil)
	r := d.handle(sockapi.Request{Op: sockapi.OpSend, Caller: sockapi.Caller{SessionID: "bbbb2222", Strict: true},
		To: "aaaa1111", Prompt: "question back", Wait: true, WaitS: 1})
	if r.Message == nil || r.Message.Failure == nil || r.Message.Failure.Reason != protocol.WouldDeadlock {
		t.Fatalf("want would_deadlock, got %+v", r)
	}
}

func TestAgentInboxOwnSession(t *testing.T) {
	d, _ := setup2(t)
	in := send(t, d, "bbbb2222", "aaaa1111", "for caller")
	other := send(t, d, "aaaa1111", "bbbb2222", "for other session")
	if !in.OK || !other.OK {
		t.Fatalf("could not seed inboxes: %+v, %+v", in, other)
	}
	r := d.handle(sockapi.Request{
		Op: sockapi.OpPeekInbox, Caller: sockapi.Caller{Strict: true, SessionID: "aaaa1111"}, Name: d.sessions["bbbb2222"].Name,
	})
	if !r.OK || len(r.Inbox) != 1 || r.Inbox[0].ID != in.Message.ID {
		t.Fatalf("want only caller's message, got %+v", r)
	}
}

func TestWrapperReloadsInterface(t *testing.T) {
	d, _ := newTestDaemon(t)
	defer d.st.db.Close()
	env := &protocol.Envelope{WantReply: true, Body: toolsFooter}
	cfg := &config.Config{}
	for i, mode := range []string{"mcp", "cli", "mcp", ""} {
		if mode == "" {
			if err := os.Remove(config.ConfigPath()); err != nil {
				t.Fatal(err)
			}
		} else {
			cfg.Interface = map[string]string{"claude": mode}
			if err := cfg.Save(); err != nil {
				t.Fatal(err)
			}
			stamp := time.Unix(int64(i+1), 0)
			if err := os.Chtimes(config.ConfigPath(), stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
		wrapped := d.wrapFor("claude", env)
		if strings.Contains(wrapped, "intercom agent reply") != (mode == "cli") ||
			!strings.Contains(wrapped, "\n"+toolsFooter+"\n</intercom-message>") {
			t.Fatalf("wrapper after %q: %s", mode, wrapped)
		}
	}
}

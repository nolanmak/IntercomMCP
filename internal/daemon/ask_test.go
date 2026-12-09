package daemon

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func askReq(caller sockapi.Caller, target, cwd, prompt string) sockapi.Request {
	return sockapi.Request{Op: sockapi.OpAsk, Caller: caller, Target: target, Cwd: cwd, Prompt: prompt, WaitS: 1}
}

// runAndAnswer lets the fake headless run "finish" with text for the in-flight message.
func runAndAnswer(t *testing.T, d *Daemon, text string) string {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deliverAll()
	for _, se := range d.sessions {
		if se.Origin == "spawned" && se.InFlight != "" {
			id := se.SessionID
			d.turnEnded(se, text)
			se.State = StateDormant
			return id
		}
	}
	t.Fatal("no spawned session with a message in flight")
	return ""
}

func TestAskSpawnsThenResumesSameSession(t *testing.T) {
	d, f := newTestDaemon(t)
	event(t, d, "claude", "SessionStart", "caller-1", 4321, nil)
	cwd := "/tmp/caller-1"
	c := sockapi.Caller{SessionID: "caller-1"}
	r := d.handle(askReq(c, "codex", "", "first question"))
	if !r.OK || r.Message == nil {
		t.Fatalf("ask: %+v", r)
	}
	s1 := runAndAnswer(t, d, "answer one")
	if v := status(d, r.Message.ID); v.Status != protocol.StReplied || !strings.Contains(v.Reply, "answer one") {
		t.Fatalf("reply: %+v", v)
	}
	d.mu.Lock()
	if d.sessions[s1].Cwd != cwd {
		t.Fatalf("ask runs in the caller session's folder, got %q", d.sessions[s1].Cwd)
	}
	d.mu.Unlock()
	r2 := d.handle(askReq(c, "codex", "/somewhere/else/ignored", "follow up"))
	s2 := runAndAnswer(t, d, "answer two")
	if s2 != s1 {
		t.Fatalf("second ask must resume %s, got %s", s1, s2)
	}
	if len(f.headless) != 2 || f.headless[1] != s1 {
		t.Fatalf("headless runs %v", f.headless)
	}
	_ = r2
	r3 := d.handle(sockapi.Request{Op: sockapi.OpAsk, Caller: c, Target: "codex", Prompt: "fresh", New: true, WaitS: 1})
	if s3 := runAndAnswer(t, d, "three"); s3 == s1 || !r3.OK {
		t.Fatalf("--new must start a new session, got %s", s3)
	}
	// A reply to an ask is never delivered into the caller session.
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := len(d.st.queryMsgs(`dir='in' AND kind='reply' AND party=?`, "caller-1")); n != 0 {
		t.Fatalf("%d replies queued for delivery into the caller", n)
	}
}

func TestAskTargetsAndPolicy(t *testing.T) {
	withKeyFile(t, "EXPLABS_API_KEY=sk-test-123\n")
	d, _ := newTestDaemon(t)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	cli := sockapi.Caller{}
	// No spawn_roots needed for ask from this machine.
	for _, tc := range []struct{ target, agent, model string }{{"claude", "claude", ""}, {"codex", "codex", ""}, {"google", "agy", ""}, {"glm", "codex", "glm"}} {
		r := d.handle(sockapi.Request{Op: sockapi.OpAsk, Caller: cli, Target: tc.target, Cwd: root, Prompt: "x", WaitS: 1, Name: "tty1"})
		if !r.OK {
			t.Fatalf("%s: %+v", tc.target, r)
		}
		d.mu.Lock()
		var found bool
		for _, se := range d.sessions {
			if se.Agent == tc.agent && se.Model == tc.model && se.Origin == "spawned" {
				found = true
			}
		}
		d.mu.Unlock()
		if !found {
			t.Errorf("%s: no %s session with model %q", tc.target, tc.agent, tc.model)
		}
	}
	if r := d.handle(sockapi.Request{Op: sockapi.OpAsk, Target: "gpt", Cwd: root, Prompt: "x"}); r.OK || r.Code != "bad_target" {
		t.Errorf("unknown target: %+v", r)
	}
	// A plain spawn still needs spawn_roots.
	r := d.handle(sockapi.Request{Op: sockapi.OpSend, Prompt: "x", Spawn: &protocol.Spawn{Agent: "codex", Cwd: root}})
	if f := status(d, r.Message.ID).Failure; f == nil || f.Reason != protocol.RejectedByPolicy {
		t.Errorf("send --spawn-agent without spawn_roots: %+v", f)
	}
	// deny.cwd refuses an ask.
	writePolicy(t, "[deny]\ncwd = [\""+root+"\"]\n")
	if r := d.handle(sockapi.Request{Op: sockapi.OpAsk, Target: "codex", Cwd: root, Prompt: "x", New: true}); r.OK || r.Code != protocol.RejectedByPolicy {
		t.Errorf("deny.cwd: %+v", r)
	}
}

func TestAskCallerResolution(t *testing.T) {
	d, _ := newTestDaemon(t)
	// An agent process with no session: refuse rather than act as the terminal.
	r := d.handle(sockapi.Request{Op: sockapi.OpAsk, Caller: sockapi.Caller{AgentPID: 99999}, Target: "codex", Cwd: "/tmp", Prompt: "x"})
	if r.OK || r.Code != "no_session" {
		t.Fatalf("%+v", r)
	}
}

func TestAskThreadFollowsRekey(t *testing.T) {
	d, _ := newTestDaemon(t)
	r := d.handle(sockapi.Request{Op: sockapi.OpAsk, Target: "codex", Cwd: "/tmp/rk", Prompt: "x", WaitS: 1, Name: "tty9"})
	if !r.OK {
		t.Fatal(r)
	}
	d.mu.Lock()
	var pending string
	for id, se := range d.sessions {
		if se.Origin == "spawned" {
			pending = id
		}
	}
	d.mu.Unlock()
	d.rekeySession(pending, "thread-real")
	d.mu.Lock()
	got := d.st.threadSession("cli:tty9", "codex", "/tmp/rk")
	d.mu.Unlock()
	if got != "thread-real" {
		t.Fatalf("thread session %q", got)
	}
}

// A Codex session that only ever ran headless (an ask thread) is resumed
// headless; codex queue would hand it to the shared app-server, which never
// runs it (seen live).
func TestHeadlessCodexThreadResumesHeadless(t *testing.T) {
	d, f := newTestDaemon(t)
	r := d.handle(sockapi.Request{Op: sockapi.OpAsk, Target: "codex", Cwd: "/tmp/q", Prompt: "one", WaitS: 1, Name: "tty3"})
	if !r.OK {
		t.Fatal(r)
	}
	sid := runAndAnswer(t, d, "a1")
	d.rekeySession(sid, "real-thread")
	d.handle(sockapi.Request{Op: sockapi.OpAsk, Target: "codex", Cwd: "/tmp/q", Prompt: "two", WaitS: 1, Name: "tty3"})
	d.mu.Lock()
	d.deliverAll()
	d.mu.Unlock()
	if len(f.queued["real-thread"]) != 0 {
		t.Fatalf("headless-only codex session must not go through codex queue: %v", f.queued)
	}
	if len(f.headless) != 2 || f.headless[1] != "real-thread" {
		t.Fatalf("want a headless resume of real-thread, got %v", f.headless)
	}
}

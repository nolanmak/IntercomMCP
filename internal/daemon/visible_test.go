package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func startingFixture(t *testing.T, d *Daemon) *Session {
	t.Helper()
	se := d.register("claude", "pending-test", t.TempDir(), "spawned")
	se.State, se.Visible = StateStarting, true
	se.SpawnToken, se.TmuxName, se.TmuxPanePID = "token", "ic-test", os.Getpid()
	se.SpawnDeadline = d.now().Unix() + 60
	se.InFlight, se.InFlightSince = protocol.NewID(), d.now().Unix()
	env := protocol.Envelope{ID: se.InFlight, From: d.selfParty(nil)}
	for _, dir := range []string{"in", "out"} {
		if err := d.st.putMsg(&Msg{ID: env.ID, Dir: dir, Kind: protocol.KindPrompt, Party: se.SessionID, Status: protocol.StAtDevice, Env: env}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.st.saveSession(se); err != nil {
		t.Fatal(err)
	}
	return se
}

func visibleHook(d *Daemon, id, token, source string, pid int) *sockapi.Response {
	payload, _ := json.Marshal(hookPayload{SessionID: id, Source: source})
	return d.handleSessionEvent(sockapi.Request{Agent: "claude", Event: "SessionStart", Payload: payload, Caller: sockapi.Caller{AgentPID: pid, SpawnToken: token}})
}

func TestVisibleJoin(t *testing.T) {
	for _, token := range []string{"token", ""} {
		t.Run(token+"-join", func(t *testing.T) {
			d, _ := newTestDaemon(t)
			se := startingFixture(t, d)
			pid := os.Getpid()
			if token != "" {
				se.TmuxPanePID = pid + 200000
			}
			visibleHook(d, "real", token, "startup", pid)
			if d.sessions["real"] != se || se.State != StateBusy || d.st.getMsg(se.InFlight, "in").Status != protocol.StDelivered {
				t.Fatalf("join failed: %+v", se)
			}
			id := se.InFlight
			for _, dir := range []string{"in", "out"} {
				if msg := d.st.getMsg(id, dir); msg.Party != "real" {
					t.Fatalf("%s party: %s", dir, msg.Party)
				}
			}
			visibleHook(d, "real", token, "startup", pid)
			visibleHook(d, "nested", "token", "startup", pid+100000)
			if se.InFlight != id || se.State != StateBusy || d.sessions["nested"] == se || d.sessions["nested"].Visible {
				t.Fatal("startup or nested hook took the slot")
			}
			visibleHook(d, "cleared", token, "clear", pid)
			next := d.sessions["cleared"]
			if se.Visible || !next.Visible || next.TmuxPanePID == 0 || next.TmuxName != "ic-test" || next.SpawnToken != "token" {
				t.Fatalf("clear did not transfer pane: old=%+v new=%+v", se, next)
			}
		})
	}
}

func TestVisibleCollision(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.tmuxCommand = func(...string) ([]byte, error) { return nil, nil }
	se := startingFixture(t, d)
	id := se.InFlight
	existing := d.register("claude", "real", se.Cwd, "interactive")
	existing.AgentPID = os.Getpid() + 100000
	visibleHook(d, "real", "token", "startup", os.Getpid())
	if d.sessions["real"] != existing || se.State != StateForgotten || status(d, id).Failure.Reason != protocol.SpawnFailed {
		t.Fatal("join replaced a live session or failed to clean up")
	}
}

func TestVisibleExpiryAndForget(t *testing.T) {
	for _, mode := range []string{"expiry", "restart", "forget"} {
		t.Run(mode, func(t *testing.T) {
			d, _ := newTestDaemon(t)
			se := startingFixture(t, d)
			id, sid := se.InFlight, se.SessionID
			if mode == "restart" {
				var err error
				d, err = New(&config.Config{Machine: "air", Login: "local"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				se = d.sessions[sid]
			}
			var calls []string
			d.tmuxCommand = func(args ...string) ([]byte, error) {
				calls = append(calls, strings.Join(args, " "))
				if strings.Contains(calls[len(calls)-1], "display-message") {
					return []byte(fmt.Sprintf("/tmp/socket %%2 %d", os.Getpid())), nil
				}
				if strings.Contains(calls[len(calls)-1], "kill-session") {
					persisted, err := d.st.loadSessions()
					if err != nil {
						t.Fatal(err)
					}
					if (persisted[sid].State == StateForgotten) != (mode == "forget") {
						t.Fatal("wrong order for kill")
					}
				}
				return []byte("workspace trust dialog"), nil
			}
			if mode == "forget" {
				d.forget(se, "user request")
			} else {
				elapsed := time.Unix(se.SpawnDeadline+1, 0)
				d.now = func() time.Time { return elapsed }
				if mode == "restart" {
					d.reconcileOnStart()
					if se.State != StateStarting || se.SpawnDeadline != elapsed.Unix()+60 {
						t.Fatal("deadline not extended")
					}
					elapsed = elapsed.Add(61 * time.Second)
				}
				d.maintain()
				failure := status(d, id).Failure
				if failure == nil || failure.Reason != protocol.SpawnFailed || !strings.Contains(failure.Detail, "workspace trust dialog") {
					t.Fatalf("failure: %+v", failure)
				}
			}
			if se.State != StateForgotten || se.Visible || len(calls) == 0 || !strings.Contains(calls[len(calls)-1], "kill-session -t ") {
				t.Fatalf("cleanup: %v %+v", calls, se)
			}
		})
	}
}

func TestVisibleRefusals(t *testing.T) {
	d, _ := newTestDaemon(t)
	root := t.TempDir()
	if err := os.WriteFile(config.PolicyPath(), []byte("spawn_roots = ['"+root+"']\nmax_visible = 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	req := sockapi.Request{To: "remote", Prompt: "hello", Spawn: &protocol.Spawn{Agent: "claude", Cwd: root, Visible: true}}
	env, _, f := d.buildPrompt(nil, req)
	if f == nil || f.Reason != protocol.RejectedByPolicy {
		t.Fatalf("remote accepted: %+v %+v", env, f)
	}
	req.To = "air"
	env, _, f = d.buildPrompt(nil, req)
	if f != nil {
		t.Fatal(f)
	}
	if f = d.acceptInbound(env, true); f == nil || f.Reason != protocol.RejectedByPolicy {
		t.Fatalf("transport accepted: %+v", f)
	}
	startingFixture(t, d)
	if f = d.acceptInbound(env, false); f == nil || f.Reason != protocol.RejectedByPolicy || f.Detail != "max_visible" {
		t.Fatalf("limit: %+v", f)
	}
}

func TestVisibleRestartFindsCodexRollout(t *testing.T) {
	d, _ := newTestDaemon(t)
	se := startingFixture(t, d)
	se.Agent, se.AgentHome = "codex", t.TempDir()
	dir := filepath.Join(se.AgentHome, "sessions", "2026", "12", "08")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	id := newUUID()
	path := filepath.Join(dir, "rollout-fixture-"+id+".jsonl")
	msgID := se.InFlight
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(file)
	for _, payload := range []map[string]string{
		{"type": "user_message", "message": `<intercom-message id="` + msgID + `">`},
		{"type": "agent_message", "message": "answer recovered"},
		{"type": "task_complete"},
	} {
		if err := enc.Encode(map[string]any{"timestamp": protocol.Now(), "type": "event_msg", "payload": payload}); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"in", "out"} {
		m := d.st.getMsg(msgID, dir)
		m.WantReply = true
		if err := d.st.putMsg(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.st.saveSession(se); err != nil {
		t.Fatal(err)
	}
	d, err = New(&config.Config{Machine: "air", Login: "local"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.tmuxCommand = func(args ...string) ([]byte, error) {
		if !strings.Contains(strings.Join(args, " "), "display-message -p -t =ic-test") {
			t.Fatalf("unexpected tmux call: %q", args)
		}
		return []byte(fmt.Sprintf("/tmp/socket %%2 %d", os.Getpid())), nil
	}
	d.reconcileOnStart()
	if joined := d.sessions[id]; joined == nil || joined.State != StateIdle || joined.TranscriptPath != path || joined.InFlight != "" {
		t.Fatalf("recovered session: %+v", joined)
	}
	if st := status(d, msgID); st.Status != protocol.StReplied || !strings.Contains(st.Reply, "answer recovered") {
		t.Fatalf("recovered result: %+v", st)
	}
}

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/policy"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func policyTarget(se *Session) policy.Target { return policy.Target{Cwd: se.Cwd, Name: se.Name} }

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// agentBin finds an agent CLI: $INTERCOM_<AGENT>_BIN, else PATH.
func agentBin(agent string) string {
	if v := os.Getenv("INTERCOM_" + strings.ToUpper(agent) + "_BIN"); v != "" {
		return v
	}
	return agent
}

// runCodexQueue delivers into a live Codex session (§7.3, S2).
func runCodexQueue(home, sessionID, text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, agentBin("codex"), "queue", "--thread", sessionID, "--message", text)
	cmd.Env = agentEnv(home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("codex queue: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if !bytes.Contains(out, []byte("Queued message")) {
		return fmt.Errorf("codex queue: unexpected output: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// runTmux pastes text into a pane with bracketed paste, then presses Enter
// after a pause so the TUI doesn't swallow it as part of the paste (S2).
func runTmux(socket, pane, text string) error {
	args := func(a ...string) []string {
		if socket != "" {
			return append([]string{"-S", socket}, a...)
		}
		return a
	}
	buf := "intercom-" + pane
	load := exec.Command("tmux", args("load-buffer", "-b", buf, "-")...)
	load.Stdin = strings.NewReader(text)
	if out, err := load.CombinedOutput(); err != nil {
		return fmt.Errorf("tmux load-buffer: %v: %s", err, out)
	}
	if out, err := exec.Command("tmux", args("paste-buffer", "-p", "-d", "-b", buf, "-t", pane)...).CombinedOutput(); err != nil {
		return fmt.Errorf("tmux paste-buffer: %v: %s", err, out)
	}
	time.Sleep(300 * time.Millisecond)
	if out, err := exec.Command("tmux", args("send-keys", "-t", pane, "Enter")...).CombinedOutput(); err != nil {
		return fmt.Errorf("tmux send-keys: %v: %s", err, out)
	}
	return nil
}

// agentEnv is the daemon environment with the session's CODEX_HOME, if any.
func agentEnv(home string) []string {
	env := os.Environ()
	if home != "" {
		env = append(env, "CODEX_HOME="+home)
	}
	return env
}

// maxRunLine is the longest output line a headless run may print (§7.9).
const maxRunLine = 64 * 1024 * 1024

// readRunLines is the one line reader of a headless run (§7.9): it passes each
// stdout line to onLine in order and returns everything read, newline-terminated.
// A line longer than max ends reading with an error.
func readRunLines(r io.Reader, max int, onLine func([]byte)) ([]byte, error) {
	var all bytes.Buffer
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, min(64*1024, max)), max)
	for sc.Scan() {
		line := sc.Bytes()
		all.Write(line)
		all.WriteByte('\n')
		onLine(line)
	}
	if err := sc.Err(); err != nil {
		_, _ = io.Copy(io.Discard, r)
		return all.Bytes(), err
	}
	return all.Bytes(), nil
}

// headlessRun tracks one daemon-started agent process.
type headlessRun struct {
	cmd       *exec.Cmd
	msgID     string
	ready     chan struct{} // closed once run.started is emitted (§7.12 order)
	started   bool
	preempted bool
}

// runStarted emits run.started for a session's new headless run and lets its
// reader go. Caller holds mu; called right after the hand-over (§7.12 order).
func (d *Daemon) runStarted(se *Session, m *Msg) {
	run := d.headless[se.SessionID]
	if run == nil || run.started {
		return
	}
	run.started = true
	d.emitFor(se, sockapi.WatchEvent{Kind: "run.started", MsgID: m.ID, Thread: m.Thread})
	close(run.ready)
}

// startHeadlessRun resumes a dormant session or spawns a new one (§7.9).
// Caller holds mu; the process finishes asynchronously.
func startHeadlessRun(d *Daemon, se *Session, m *Msg, spawn *protocol.Spawn) error {
	pol := d.pol.Get()
	perm, err := permissionArgs(se.Agent, pol.HeadlessPermissionMode)
	if err != nil {
		return err
	}
	h, err := headlessCommand(se, spawn != nil, perm, wrapFor(se.Agent, &m.Env))
	if err != nil {
		return err
	}
	cmd := h.cmd
	cmd.Dir = se.Cwd
	cmd.Env = append(append(agentEnv(se.AgentHome), h.env...), "INTERCOM_RUN="+m.ID, "INTERCOM_SESSION_ID="+se.SessionID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout, stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", se.Agent, err)
	}
	run := &headlessRun{cmd: cmd, msgID: m.ID, ready: make(chan struct{})}
	d.headless[se.SessionID] = run
	sessionID := se.SessionID
	initialAsk := se.AskSpawn == m.ID
	name, agent, thread := se.Name, se.Agent, m.Thread
	var norm *normalizer
	if profile(agent).streams {
		norm = newNormalizer(agent)
	}
	timeout := pol.HeadlessTimeoutD()
	timer := time.AfterFunc(timeout, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })

	go func() {
		select {
		case <-run.ready:
		case <-time.After(5 * time.Second): // started outside deliverAll (tests)
		}
		out, rerr := readRunLines(stdoutPipe, maxRunLine, func(line []byte) {
			if h.idFromLine != nil && strings.HasPrefix(sessionID, "pending-") {
				if id := h.idFromLine(line); id != "" {
					d.rekeySession(sessionID, id)
					sessionID = id
				}
			}
			if norm != nil {
				for _, ev := range norm.line(line) {
					ev.SessionID, ev.Session, ev.Agent, ev.MsgID, ev.Thread = sessionID, name, agent, run.msgID, thread
					d.ring.emit(ev)
				}
			}
		})
		if norm != nil && norm.dropped > 0 {
			d.logf("watch normalizer dropped %d unrecognised %s output lines", norm.dropped, agent)
		}
		stdout.Write(out)
		if rerr != nil {
			// A line over the limit ends reading; the run gets no text (§7.9).
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		werr := cmd.Wait()
		if rerr != nil && werr == nil {
			werr = rerr
		}
		timedOut := !timer.Stop()
		text := ""
		if werr == nil {
			text = h.result(stdout.Bytes())
		}
		h.cleanup()
		if text == "" {
			d.logf("headless %s run for %s ended without text (err=%v): %s", se.Agent, sessionID, werr, trunc(strings.TrimSpace(stderr.String()), 500))
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		detail := "ok"
		switch {
		case run.preempted:
			detail = "preempted"
		case timedOut:
			detail = "timeout"
		case text == "":
			detail = "no_text"
		}
		d.ring.emit(sockapi.WatchEvent{Kind: "run.ended", SessionID: sessionID, Session: name, Agent: agent, MsgID: run.msgID, Thread: thread, Detail: detail})
		cur := d.sessions[sessionID]
		if d.headless[sessionID] == run {
			delete(d.headless, sessionID)
		}
		if cur == nil {
			return
		}
		if cur.InFlight == run.msgID {
			if timedOut {
				d.failInFlight(cur, protocol.TurnTimeout, "headless run exceeded headless_timeout")
			} else {
				d.turnEnded(cur, text)
			}
		}
		if initialAsk && !run.preempted && (werr != nil || strings.HasPrefix(sessionID, "pending-")) {
			d.forget(cur, "initial ask could not establish a conversation")
			return
		}
		if cur.State == StateRunningHeadless {
			cur.State = StateDormant
		}
		cur.LastActivity = d.now().Unix()
		_ = d.st.saveSession(cur)
		d.syncSession(cur)
		d.poke()
	}()
	return nil
}

// rekeySession renames a provisional Codex spawn id to its real thread id.
func (d *Daemon) rekeySession(oldID, newID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rekeyLocked(oldID, newID)
}

// rekeyLocked is the one re-key (§6.3). Caller holds mu.
func (d *Daemon) rekeyLocked(oldID, newID string) {
	se := d.sessions[oldID]
	if se == nil {
		return
	}
	delete(d.sessions, oldID)
	_ = d.st.deleteSession(oldID)
	se.SessionID = newID
	d.sessions[newID] = se
	if run := d.headless[oldID]; run != nil {
		delete(d.headless, oldID)
		d.headless[newID] = run
	}
	_, _ = d.st.db.Exec(`UPDATE messages SET party=? WHERE party=?`, newID, oldID)
	_, _ = d.st.db.Exec(`UPDATE threads SET session_id=? WHERE session_id=?`, newID, oldID)
	_, _ = d.st.db.Exec(`UPDATE ask_messages SET session_id=? WHERE session_id=?`, newID, oldID)
	d.ring.alias(oldID, newID)
	_ = d.st.saveSession(se)
	if d.transport != nil && !profile(se.Agent).noTools {
		d.transport.SyncSessions(false, []protocol.SessionInfo{d.info(se)}, []string{oldID})
	}
}

// preemptHeadless kills a headless run because a human resumed the session (§6.3).
func (d *Daemon) preemptHeadless(se *Session) {
	run := d.headless[se.SessionID]
	if run == nil {
		return
	}
	delete(d.headless, se.SessionID)
	run.preempted = true
	pid := run.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	go func() {
		time.Sleep(10 * time.Second)
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}()
	if se.InFlight == run.msgID {
		d.failInFlight(se, protocol.Preempted, "the session was resumed interactively")
	}
}

func (d *Daemon) handleDevices() *sockapi.Response {
	d.mu.Lock()
	t := d.transport
	d.mu.Unlock()
	if t == nil {
		return errResp("not_signed_in", "this device is not connected to a hub")
	}
	devs, err := t.Devices()
	if err != nil {
		return errResp("hub_error", err.Error())
	}
	return &sockapi.Response{OK: true, Devices: devs}
}

func (d *Daemon) handleRevoke(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	t := d.transport
	d.mu.Unlock()
	if t == nil {
		return errResp("not_signed_in", "this device is not connected to a hub")
	}
	if err := t.Revoke(req.Machine); err != nil {
		return errResp("hub_error", err.Error())
	}
	return &sockapi.Response{OK: true}
}

// unused import guard
var _ = filepath.Base

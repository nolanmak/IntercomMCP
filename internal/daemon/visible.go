package daemon

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// Visible spawn (spec §7.9; D21, D23, D24).

const spawnJoinWindow = 60 * time.Second

// visibleFlags is the non-prompting interactive permission mapping (D23),
// filled from spike S7. A missing mode means a visible spawn is refused.
var visibleFlags = map[string]map[string][]string{
	"claude": {
		"default": {"--permission-mode", "dontAsk"},
		"bypass":  {"--permission-mode", "bypassPermissions"},
	},
	"codex": {
		"default": {"-a", "never", "-s", "read-only"},
		"edits":   {"-a", "never", "-s", "workspace-write"},
		"bypass":  {"--dangerously-bypass-approvals-and-sandbox"},
	},
}

// tmuxLaunch is one visible spawn's tmux session.
type tmuxLaunch struct {
	name   string
	cwd    string
	argv   []string // the agent command, run after the prompt-file wrapper
	prompt string
	env    []string // secrets (model key): written to a 0600 file the wrapper sources, never argv
}

// tmuxRunner drives the dedicated `tmux -L intercom` server (replaceable in tests).
type tmuxRunner interface {
	available() error
	launch(l tmuxLaunch) (socket, pane string, panePID int, err error)
	captureTail(socket, pane string) string
	kill(socket, pane, name string)
	paneAlive(socket, pane string) bool
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// liveVisible counts visible sessions that hold a max_visible slot.
func (d *Daemon) liveVisible() int {
	n := 0
	for _, se := range d.sessions {
		if se.Visible && (se.State == StateStarting || se.live()) {
			n++
		}
	}
	return n
}

// acceptVisible registers and launches a visible spawn (§7.9). Caller holds mu.
func (d *Daemon) acceptVisible(env *protocol.Envelope, viaHub bool) *protocol.Failure {
	sp := env.Spawn
	if viaHub {
		return &protocol.Failure{Reason: protocol.RejectedByPolicy, Detail: "visible spawn is same-device only"}
	}
	if !profile(sp.Agent).visibleSpawn {
		return &protocol.Failure{Reason: protocol.SpawnFailed, Detail: "visible spawn not supported for " + sp.Agent}
	}
	pol := d.pol.Get()
	cwd, err := pol.CheckSpawn(sp.Cwd)
	if err != nil {
		reason := protocol.RejectedByPolicy
		if strings.HasPrefix(err.Error(), "spawn_failed") {
			reason = protocol.SpawnFailed
		}
		return &protocol.Failure{Reason: reason, Detail: err.Error()}
	}
	if d.liveVisible() >= pol.MaxVisible {
		return &protocol.Failure{Reason: protocol.RejectedByPolicy, Detail: "max_visible"}
	}
	flags, ok := visibleFlags[sp.Agent][pol.HeadlessPermissionMode]
	if !ok {
		return &protocol.Failure{Reason: protocol.RejectedByPolicy, Detail: "no non-prompting flags for " + pol.HeadlessPermissionMode}
	}
	if err := d.tmux.available(); err != nil {
		return &protocol.Failure{Reason: protocol.SpawnFailed, Detail: err.Error()}
	}
	bin, err := d.lookPath(agentBin(sp.Agent))
	if err != nil {
		return &protocol.Failure{Reason: protocol.SpawnFailed, Detail: sp.Agent + " not found: " + err.Error()}
	}

	id := "pending-" + strings.TrimPrefix(protocol.NewID(), "msg_")
	if profile(sp.Agent).spawnIDKnown {
		id = newUUID()
	}
	var modelEnv, modelArgs []string
	if sp.Model != "" {
		m, _ := resolveModel(sp.Model)
		modelEnv, _ = m.env(sp.Agent)
		modelArgs = m.args(sp.Agent)
	}
	se := d.register(sp.Agent, id, cwd, "spawned")
	se.Model = sp.Model
	now := d.now()
	se.State, se.Visible = StateStarting, true
	se.SpawnToken = randomHex(16)
	se.SpawnDeadline = now.Add(spawnJoinWindow).Unix()
	se.TmuxName = "ic-" + se.Name + "-" + se.SpawnToken[:8]
	m := &Msg{ID: env.ID, Dir: "in", Kind: env.Kind, Env: *env, Status: protocol.StAtDevice, Party: se.SessionID,
		Thread: env.Thread, WantReply: env.WantReply, Expires: env.Expiry().Unix()}
	_ = d.st.putMsg(m)
	// Reserve the slot; the hand-over is the join (§6.5 step 0).
	se.InFlight, se.InFlightSince, se.TurnStarted = m.ID, now.Unix(), false
	se.HandlingHops, se.HandlingThread = env.Hops, env.Thread
	_ = d.st.saveSession(se)
	d.reportStatus(env, protocol.StAtDevice, nil, d.selfParty(se).FullAddress())
	d.emitFor(se, sockapi.WatchEvent{Kind: "session.spawned", MsgID: env.ID, Thread: env.Thread, Peer: env.From.FullAddress(), Detail: "visible"})

	argv := []string{"/usr/bin/env", "-u", "INTERCOM_RUN", "-u", "INTERCOM_SESSION_ID",
		"INTERCOM_SPAWN=" + se.SpawnToken, "PATH=" + os.Getenv("PATH")}
	for _, k := range []string{"INTERCOM_HOME", "CODEX_HOME"} {
		if v := os.Getenv(k); v != "" {
			argv = append(argv, k+"="+v)
		}
	}
	argv = append(argv, bin)
	if profile(sp.Agent).spawnIDKnown {
		argv = append(argv, "--session-id", se.SessionID)
	}
	argv = append(append(argv, modelArgs...), flags...)
	socket, pane, panePID, err := d.tmux.launch(tmuxLaunch{name: se.TmuxName, cwd: cwd, argv: argv, prompt: d.wrapFor(se.Agent, &m.Env), env: modelEnv})
	if err != nil {
		d.failIn(m, protocol.SpawnFailed, "tmux: "+err.Error())
		se.InFlight = ""
		d.forget(se, "visible spawn failed to launch")
		return nil
	}
	if se.State != StateStarting {
		d.tmux.kill(socket, pane, se.TmuxName) // forgotten while launching
		return nil
	}
	se.TmuxSocket, se.TmuxPane, se.TmuxPanePID = socket, pane, panePID
	_ = d.st.saveSession(se)
	d.logf("visible spawn %s (%s) in tmux %s", se.Name, se.Agent, pane)
	return nil
}

// msgIDIn reports whether the first 64 KiB of path mention the message id.
func msgIDIn(path, id string) bool {
	if path == "" || id == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 64*1024))
	s := string(b)
	return strings.Contains(s, `id="`+id+`"`) || strings.Contains(s, `id=\"`+id+`\"`)
}

func realOrSelf(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// findJoin returns the starting visible session a hook belongs to (§6.5 step 0):
// by token, else by pane ancestry, else by message id. Caller holds mu.
func (d *Daemon) findJoin(req sockapi.Request, p hookPayload) *Session {
	var starting []*Session
	for _, se := range d.sessions {
		if se.State == StateStarting && se.Agent == req.Agent {
			starting = append(starting, se)
		}
	}
	if len(starting) == 0 {
		return nil
	}
	if tok := req.Caller.SpawnToken; tok != "" {
		for _, se := range starting {
			if se.SpawnToken == tok {
				return se
			}
		}
	}
	if pid := req.Caller.AgentPID; pid > 0 {
		anc := d.ancestors(pid)
		for _, se := range starting {
			if se.TmuxPanePID > 0 && slices.Contains(anc, se.TmuxPanePID) {
				return se
			}
		}
	}
	cwd := realOrSelf(p.Cwd)
	for _, se := range starting {
		if cwd != realOrSelf(se.Cwd) {
			continue
		}
		if strings.Contains(p.Prompt, `id="`+se.InFlight+`"`) || msgIDIn(p.TranscriptPath, se.InFlight) {
			return se
		}
	}
	return nil
}

// join attaches the agent's first hook to a starting visible session; it is
// the hand-over (§6.5 step 0, §7.9 step 3). Caller holds mu.
func (d *Daemon) join(se *Session, sessionID string, pid int, transcript string) bool {
	if sessionID != "" && sessionID != se.SessionID {
		if other := d.sessions[sessionID]; other != nil && other != se {
			if other.live() && other.AgentPID > 0 && other.AgentPID != pid {
				d.logf("visible join refused: %s already live with another pid", sessionID)
				return false
			}
			d.forget(other, "replaced by a visible spawn's join")
			delete(d.sessions, sessionID)
			_ = d.st.deleteSession(sessionID)
		}
		d.rekeyLocked(se.SessionID, sessionID)
	}
	se.AgentPID = pid
	se.TranscriptPath = orStr(transcript, se.TranscriptPath)
	if fi, err := os.Stat(se.TranscriptPath); err == nil {
		se.TranscriptOff = fi.Size()
	}
	se.State = StateBusy
	se.BusySince = d.now().Unix()
	if m := d.st.getMsg(se.InFlight, "in"); m != nil && m.Status == protocol.StAtDevice {
		d.handOver(se, m, false)
	}
	_ = d.st.saveSession(se)
	d.logf("visible spawn %s joined as %s", se.Name, se.SessionID)
	return true
}

// expireStarting fails a visible spawn that never joined (§7.9 step 4). Caller holds mu.
func (d *Daemon) expireStarting(se *Session) {
	socket, pane, name := se.TmuxSocket, se.TmuxPane, se.TmuxName
	text := "(no pane)"
	if pane != "" && d.tmux.paneAlive(socket, pane) {
		text = d.tmux.captureTail(socket, pane)
	}
	if m := d.st.getMsg(se.InFlight, "in"); m != nil && !protocol.Terminal(m.Status, true) {
		d.failIn(m, protocol.SpawnFailed, "agent did not register:\n"+trunc(strings.TrimSpace(text), 2048))
	}
	se.InFlight, se.TurnStarted, se.InFlightSince = "", false, 0
	d.tmux.kill(socket, pane, name)
	d.clearVisible(se)
	d.forget(se, "visible spawn did not register")
}

func (d *Daemon) clearVisible(se *Session) {
	se.Visible = false
	se.TmuxSocket, se.TmuxPane, se.TmuxPanePID, se.TmuxName = "", "", 0, ""
}

// killVisible kills a visible session's tmux session and clears its fields.
func (d *Daemon) killVisible(se *Session) {
	if !se.Visible {
		return
	}
	socket, pane, name := se.TmuxSocket, se.TmuxPane, se.TmuxName
	d.clearVisible(se)
	d.tmux.kill(socket, pane, name)
}

// reconcileStarting handles a starting session after a daemon restart (§7.9). Caller holds mu.
func (d *Daemon) reconcileStarting(se *Session) {
	if se.TmuxPane != "" && !d.tmux.paneAlive(se.TmuxSocket, se.TmuxPane) {
		d.expireStarting(se)
		return
	}
	if d.recoverJoin(se) {
		return
	}
	now := d.now().Unix()
	if now >= se.SpawnDeadline {
		d.expireStarting(se)
		return
	}
	if se.SpawnDeadline-now < 10 {
		se.SpawnDeadline = now + int64(spawnJoinWindow/time.Second)
	}
}

// recoverJoin finds an agent that started while the daemon was down by its
// transcript, which holds the message id (§7.9 daemon restart).
func (d *Daemon) recoverJoin(se *Session) bool {
	home, _ := os.UserHomeDir()
	var path, id string
	switch se.Agent {
	case "claude":
		matches, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", se.SessionID+".jsonl"))
		for _, m := range matches {
			if msgIDIn(m, se.InFlight) {
				path, id = m, se.SessionID
			}
		}
	case "codex":
		root := os.Getenv("CODEX_HOME")
		if root == "" {
			root = filepath.Join(home, ".codex")
		}
		path, id = findRollout(filepath.Join(root, "sessions"), se.InFlight, time.Unix(se.Created, 0))
	}
	if path == "" {
		return false
	}
	if !d.join(se, id, se.TmuxPanePID, path) {
		return false
	}
	if text, ok := lastCompletedTurn(path, se.InFlightSince); ok {
		d.turnEnded(se, text)
		se.State = StateIdle
	}
	return true
}

var rolloutID = regexp.MustCompile(`rollout-.*-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`)

// findRollout returns a Codex rollout created after since whose first user
// message carries the message id, and its thread id.
func findRollout(dir, msgID string, since time.Time) (string, string) {
	var found, id string
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || fi.ModTime().Before(since) {
			return nil
		}
		if m := rolloutID.FindStringSubmatch(p); m != nil && msgIDIn(p, msgID) {
			found, id = p, m[1]
		}
		return nil
	})
	return found, id
}

// localSession is the sessions-op detail for `intercom attach`.
func (d *Daemon) localSession(se *Session) *sockapi.LocalSession {
	ls := &sockapi.LocalSession{SessionID: se.SessionID, Name: se.Name, State: se.State, Visible: se.Visible,
		TmuxSocket: se.TmuxSocket, TmuxPane: se.TmuxPane, InFlight: se.InFlight}
	if m := d.st.getMsg(se.InFlight, "in"); m != nil {
		ls.InFlightFrom = m.Env.From.FullAddress()
	}
	return ls
}

// ---------------------------------------------------------------- real tmux

type realTmux struct{}

func tmuxConf() string {
	p := filepath.Join(config.Home(), "tmux.conf")
	_ = os.WriteFile(p, []byte("source-file -q ~/.tmux.conf\nset -g remain-on-exit on\n"), 0o600)
	return p
}

var tmuxVersion = regexp.MustCompile(`tmux (?:next-)?(\d+)\.(\d+)`)

func (realTmux) available() error {
	out, err := exec.Command("tmux", "-V").Output()
	if err != nil {
		return fmt.Errorf("tmux not found")
	}
	m := tmuxVersion.FindStringSubmatch(string(out))
	if m == nil {
		return nil
	}
	maj, _ := strconv.Atoi(m[1])
	mnr, _ := strconv.Atoi(m[2])
	if maj < 3 || (maj == 3 && mnr < 2) {
		return fmt.Errorf("tmux 3.2 or later is required (found %s)", strings.TrimSpace(string(out)))
	}
	return nil
}

// promptWrapper reads the prompt file ($1) and an env file ($2, sourced if
// non-empty: model keys), deletes both, then execs the agent with the prompt.
const promptWrapper = `p=$(cat "$1"); rm -f "$1"; e=$2; shift 2; if [ -s "$e" ]; then set -a; . "$e"; set +a; fi; rm -f "$e"; exec "$@" "$p"`

func (realTmux) launch(l tmuxLaunch) (string, string, int, error) {
	f, err := os.CreateTemp("", "intercom-prompt-*")
	if err != nil {
		return "", "", 0, err
	}
	_ = f.Chmod(0o600)
	_, _ = f.WriteString(l.prompt)
	f.Close()
	ef, err := os.CreateTemp("", "intercom-env-*")
	if err != nil {
		os.Remove(f.Name())
		return "", "", 0, err
	}
	_ = ef.Chmod(0o600)
	for _, kv := range l.env {
		k, v, _ := strings.Cut(kv, "=")
		_, _ = fmt.Fprintf(ef, "%s='%s'\n", k, strings.ReplaceAll(v, "'", `'\''`))
	}
	ef.Close()
	args := []string{"-L", "intercom", "-f", tmuxConf(), "new-session", "-d", "-P", "-F", "#{socket_path} #{pane_id} #{pane_pid}",
		"-s", l.name, "-x", "200", "-y", "50", "-c", l.cwd, "--", "/bin/sh", "-c", promptWrapper, "sh", f.Name(), ef.Name()}
	out, err := exec.Command("tmux", append(args, l.argv...)...).CombinedOutput()
	if err != nil {
		os.Remove(f.Name())
		os.Remove(ef.Name())
		return "", "", 0, fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	fields := strings.Fields(string(out))
	if len(fields) < 3 {
		return "", "", 0, fmt.Errorf("unexpected tmux output %q", out)
	}
	pid, _ := strconv.Atoi(fields[2])
	return fields[0], fields[1], pid, nil
}

func (realTmux) captureTail(socket, pane string) string {
	out, _ := exec.Command("tmux", "-S", socket, "capture-pane", "-p", "-t", pane, "-S", "-40").Output()
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) != "" {
			lines = append(lines, sc.Text())
		}
	}
	return strings.Join(lines, "\n")
}

func (realTmux) kill(socket, pane, name string) {
	if socket != "" && pane != "" {
		if exec.Command("tmux", "-S", socket, "kill-session", "-t", pane).Run() == nil {
			return
		}
	}
	if name != "" {
		_ = exec.Command("tmux", "-L", "intercom", "kill-session", "-t", "="+name).Run()
	}
}

func (realTmux) paneAlive(socket, pane string) bool {
	out, err := exec.Command("tmux", "-S", socket, "display", "-p", "-t", pane, "#{pane_dead}").Output()
	return err == nil && strings.TrimSpace(string(out)) == "0"
}

// processAncestors returns pid and its ancestors (up to 12 levels).
func processAncestors(pid int) []int {
	out := []int{pid}
	for i := 0; i < 12 && pid > 1; i++ {
		b, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			break
		}
		ppid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || ppid <= 1 {
			break
		}
		out = append(out, ppid)
		pid = ppid
	}
	return out
}

package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/procs"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func visibleRemoteFailure() *protocol.Failure {
	return &protocol.Failure{Reason: protocol.RejectedByPolicy, Detail: "visible spawn is same-device only"}
}

var tmuxVersion = regexp.MustCompile(`^tmux ([0-9]+)\.([0-9]+)`)

func tmuxCommand(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "tmux", args...).CombinedOutput()
}

func (d *Daemon) acceptVisible(env *protocol.Envelope) *protocol.Failure {
	spawn := env.Spawn
	p := profile(spawn.Agent)
	fail := func(detail string) *protocol.Failure {
		return &protocol.Failure{Reason: protocol.SpawnFailed, Detail: detail}
	}
	reject := func(detail string) *protocol.Failure {
		return &protocol.Failure{Reason: protocol.RejectedByPolicy, Detail: detail}
	}
	if p.visiblePermissions == nil {
		return fail("visible spawn not supported for " + spawn.Agent)
	}
	pol := d.pol.Get()
	cwd, err := pol.CheckSpawn(spawn.Cwd)
	if err != nil {
		if strings.HasPrefix(err.Error(), "spawn_failed") {
			return fail(err.Error())
		}
		return reject(err.Error())
	}
	count := 0
	for _, se := range d.sessions {
		if se.Visible && (se.State == StateStarting || se.live()) {
			count++
		}
	}
	if count >= pol.MaxVisible {
		return reject("max_visible")
	}
	flags := p.visiblePermissions[pol.HeadlessPermissionMode]
	if flags == nil {
		return reject("no non-prompting flags for " + pol.HeadlessPermissionMode)
	}
	version, err := d.tmuxCommand("-V")
	match := tmuxVersion.FindStringSubmatch(string(version))
	if err != nil || match == nil {
		return fail("tmux 3.2 or newer is required")
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	if major < 3 || (major == 3 && minor < 2) {
		return fail("tmux 3.2 or newer is required")
	}
	bin, err := exec.LookPath(agentBin(spawn.Agent))
	if err != nil {
		return fail(err.Error())
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		return fail(err.Error())
	}

	id := "pending-" + strings.TrimPrefix(protocol.NewID(), "msg_")
	if p.spawnIDKnown {
		id = newUUID()
	}
	now := d.now().Unix()
	se := d.newSession(spawn.Agent, id, cwd, "spawned")
	se.Visible, se.State = true, StateStarting
	se.SpawnToken = newUUID()
	se.SpawnDeadline = now + 60
	se.TmuxName = "ic-" + se.Name + "-" + shortID(se.SpawnToken)
	if spawn.Agent == "codex" {
		se.AgentHome = os.Getenv("CODEX_HOME")
	}
	se.InFlight, se.InFlightSince = env.ID, now
	se.HandlingHops, se.HandlingThread = env.Hops, env.Thread
	msg := &Msg{ID: env.ID, Dir: "in", Kind: env.Kind, Env: *env, Status: protocol.StAtDevice,
		Party: id, Thread: env.Thread, WantReply: env.WantReply, Expires: env.Expiry().Unix()}
	messages := []*Msg{msg}
	if out := d.st.getMsg(env.ID, "out"); out != nil {
		out.Status, out.Spawned = protocol.StAtDevice, d.selfParty(se).FullAddress()
		messages = append(messages, out)
	}
	if err := d.st.writeSession(se, id, messages...); err != nil {
		return fail(err.Error())
	}
	d.sessions[id] = se
	d.syncSession(se)
	go d.launchVisible(*se, bin, flags, protocol.Wrap(env))
	return nil
}

const paneFormat = "#{socket_path} #{pane_id} #{pane_pid}"
const promptWrapper = `p=$(cat "$1") || exit; rm -f "$1"; shift; exec "$@" "$p"`

func (d *Daemon) launchVisible(se Session, bin string, flags []string, prompt string) {
	// The deterministic filename also lets restart/forget remove an unread prompt.
	promptPath := visiblePromptPath(se.SpawnToken)
	file, err := os.OpenFile(promptPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	var out []byte
	if err == nil {
		_, err = io.WriteString(file, prompt)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
	}
	if err == nil {
		args := []string{"-L", "intercom", "-f", "/dev/null", "start-server", ";", "set-option", "-g", "remain-on-exit", "on", ";",
			"new-session", "-d", "-P", "-F", paneFormat, "-s", se.TmuxName, "-c", se.Cwd, "--",
			"/bin/sh", "-c", promptWrapper, "sh", file.Name(), "/usr/bin/env", "-u", "INTERCOM_RUN", "-u", "INTERCOM_SESSION_ID",
			"INTERCOM_SPAWN=" + se.SpawnToken, "INTERCOM_HOME=" + filepath.Dir(promptPath), "PATH=" + os.Getenv("PATH")}
		if se.AgentHome != "" {
			args = append(args, "CODEX_HOME="+se.AgentHome)
		}
		args = append(args, bin)
		if profile(se.Agent).spawnIDKnown {
			args = append(args, "--session-id", se.SessionID)
		}
		args = append(args, flags...)
		out, err = d.tmuxCommand(args...)
		if err == nil && !setPane(&se, out) {
			err = fmt.Errorf("invalid tmux pane details")
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, current := range d.sessions {
		if current.Visible && current.SpawnToken == se.SpawnToken {
			if err != nil {
				d.failVisible(current, fmt.Sprintf("tmux launch: %v: %s", err, strings.TrimSpace(string(out))))
			} else {
				current.TmuxSocket, current.TmuxPane, current.TmuxPanePID = se.TmuxSocket, se.TmuxPane, se.TmuxPanePID
				_ = d.st.saveSession(current)
			}
			return
		}
	}
	d.killVisible(se)
}

func visiblePromptPath(token string) string {
	home, err := filepath.Abs(config.Home())
	if err != nil {
		home = config.Home()
	}
	return filepath.Join(home, ".spawn-"+token)
}

func setPane(se *Session, out []byte) bool {
	// Socket paths may contain spaces. The last two fields are the pane id and pid.
	line := strings.TrimSpace(string(out))
	i := strings.LastIndex(line, " ")
	if i < 0 {
		return false
	}
	pid, err := strconv.Atoi(line[i+1:])
	if err != nil || pid <= 0 {
		return false
	}
	line = line[:i]
	j := strings.LastIndex(line, " ")
	if j <= 0 || !strings.HasPrefix(line[j+1:], "%") {
		return false
	}
	se.TmuxSocket, se.TmuxPane, se.TmuxPanePID = line[:j], line[j+1:], pid
	return true
}

func (se Session) paneTarget() (server []string, target string) {
	if se.TmuxSocket != "" && se.TmuxPane != "" {
		return []string{"-S", se.TmuxSocket}, se.TmuxPane
	}
	return []string{"-L", "intercom"}, "=" + se.TmuxName
}

func (se Session) captureTarget() ([]string, string) {
	server, target := se.paneTarget()
	if se.TmuxSocket == "" || se.TmuxPane == "" {
		// A colon selects the session's active window for pane-target commands.
		target += ":"
	}
	return server, target
}

func (d *Daemon) killVisible(se Session) {
	if !se.Visible {
		return
	}
	if se.SpawnToken != "" {
		_ = os.Remove(visiblePromptPath(se.SpawnToken))
	}
	server, target := se.paneTarget()
	if out, err := d.tmuxCommand(append(server, "kill-session", "-t", target)...); err != nil {
		d.logf("kill tmux session %s: %v: %s", se.TmuxName, err, out)
	}
}

func (d *Daemon) expireVisible(se *Session) {
	d.expireVisibleWithReason(se, "agent did not register")
}

func (d *Daemon) expireVisibleWithReason(se *Session, reason string) {
	server, target := se.captureTarget()
	out, err := d.tmuxCommand(append(server, "capture-pane", "-p", "-S", "-40", "-t", target)...)
	detail := "(no pane)"
	if err == nil {
		lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
		if len(lines) > 40 {
			lines = lines[len(lines)-40:]
		}
		detail = strings.TrimSpace(strings.Join(lines, "\n"))
		if len(detail) > 2048 {
			detail = strings.ToValidUTF8(detail[:2048], "")
		}
	}
	d.failVisible(se, reason+"\n"+detail)
}

func (d *Daemon) failVisible(se *Session, detail string) {
	d.failInFlight(se, protocol.SpawnFailed, detail)
	d.killVisible(*se)
	se.clearPane()
	d.forget(se, detail)
}

func (se *Session) clearPane() {
	se.Visible = false
	se.TmuxSocket, se.TmuxPane, se.TmuxName = "", "", ""
	se.TmuxPanePID, se.SpawnDeadline = 0, 0
}

func (d *Daemon) startingByToken(c sockapi.Caller) *Session {
	if c.SpawnToken != "" {
		for _, se := range d.sessions {
			if se.State == StateStarting && se.SpawnToken == c.SpawnToken {
				return se
			}
		}
	}
	return nil
}

func (d *Daemon) visibleMatch(req sockapi.Request, p hookPayload) *Session {
	if se := d.startingByToken(req.Caller); se != nil && se.Agent == req.Agent &&
		(!profile(se.Agent).spawnIDKnown || strings.HasPrefix(se.SessionID, "pending-") || p.SessionID == se.SessionID) {
		return se
	}
	// Check the ancestry once, only when there is a candidate.
	var candidates []*Session
	for _, se := range d.sessions {
		if se.State == StateStarting && se.Agent == req.Agent {
			candidates = append(candidates, se)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	for _, pid := range procs.Ancestors(req.Caller.AgentPID) {
		for _, se := range candidates {
			if pid == se.TmuxPanePID && (!profile(se.Agent).spawnIDKnown || strings.HasPrefix(se.SessionID, "pending-") || p.SessionID == se.SessionID) {
				return se
			}
		}
	}
	cwd, err := filepath.EvalSymlinks(p.Cwd)
	if err != nil {
		return nil
	}
	first := firstUserMessage(p.TranscriptPath)
	for _, se := range candidates {
		marker := `id="` + se.InFlight + `"`
		if cwd == se.Cwd && (strings.Contains(p.Prompt, marker) || strings.Contains(first, marker)) {
			return se
		}
	}
	return nil
}

func firstUserMessage(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	lines := bufio.NewScanner(io.LimitReader(f, 64<<10))
	lines.Buffer(make([]byte, 4096), 64<<10)
	for lines.Scan() {
		var e struct {
			Type    string
			Message struct {
				Role    string
				Content json.RawMessage
			}
			Payload struct {
				Type, Role, Message string
				Content             json.RawMessage
			}
		}
		if json.Unmarshal(lines.Bytes(), &e) != nil {
			continue
		}
		switch {
		case e.Type == "user" && e.Message.Role == "user":
			return entryText(e.Message.Content)
		case e.Type == "event_msg" && e.Payload.Type == "user_message":
			return e.Payload.Message
		case e.Type == "response_item" && e.Payload.Role == "user":
			var parts []struct{ Type, Text string }
			_ = json.Unmarshal(e.Payload.Content, &parts)
			var text strings.Builder
			for _, part := range parts {
				if part.Type == "input_text" {
					text.WriteString(part.Text)
				}
			}
			return text.String()
		}
	}
	return ""
}

func (d *Daemon) joinVisible(se *Session, id string, pid int, path string, started bool) error {
	now := d.now().Unix()
	m := d.st.getMsg(se.InFlight, "in")
	if m == nil || m.Status != protocol.StAtDevice {
		return fmt.Errorf("missing reserved message")
	}
	joined := *se
	joined.State, joined.AgentPID, joined.TranscriptPath = StateBusy, pid, path
	joined.LastActivity, joined.BusySince = now, now
	joined.SpawnDeadline, joined.TurnStarted = 0, started
	m.Status, m.Party = protocol.StDelivered, id
	messages := []*Msg{m}
	if out := d.st.getMsg(m.ID, "out"); out != nil && protocol.Advances(out.Status, protocol.StDelivered) {
		out.Status = protocol.StDelivered
		if out.Party == se.SessionID {
			out.Party = id
		}
		messages = append(messages, out)
	}
	if err := d.rekeySession(se, joined, id, pid, messages...); err != nil {
		return err
	}
	d.notify(m.ID)
	return nil
}

// recoverVisible finds a pane by its durable name even if launch never stored its IDs.
func (d *Daemon) recoverVisible(se *Session) {
	server, target := se.captureTarget()
	out, err := d.tmuxCommand(append(server, "display-message", "-p", "-t", target, paneFormat)...)
	if err != nil || !setPane(se, out) {
		d.expireVisible(se)
		return
	}
	if pidAlive(se.TmuxPanePID) {
		if id, path := visibleTranscript(se); id != "" {
			if err := d.joinVisible(se, id, se.TmuxPanePID, path, true); err != nil {
				d.expireVisibleWithReason(se, err.Error())
			}
			return
		}
	}
	now := d.now().Unix()
	if se.SpawnDeadline <= now+10 {
		se.SpawnDeadline = now + 60
	}
}

func visibleTranscript(se *Session) (id, path string) {
	home, _ := os.UserHomeDir()
	var pattern string
	switch se.Agent {
	case "claude":
		root := orStr(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude"))
		pattern = filepath.Join(root, "projects", "*", se.SessionID+".jsonl")
	case "codex":
		root := orStr(se.AgentHome, filepath.Join(home, ".codex"))
		pattern = filepath.Join(root, "sessions", "*", "*", "*", "rollout-*.jsonl")
	default:
		return "", ""
	}
	paths, _ := filepath.Glob(pattern)
	for _, candidate := range paths {
		fi, err := os.Stat(candidate)
		if err != nil || fi.ModTime().Unix() < se.Created {
			continue
		}
		if !strings.Contains(firstUserMessage(candidate), `id="`+se.InFlight+`"`) {
			continue
		}
		if path != "" {
			return "", ""
		} // ambiguous rollout
		id, path = se.SessionID, candidate
		if se.Agent == "codex" {
			stem := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			if len(stem) < 36 {
				return "", ""
			}
			id = stem[len(stem)-36:]
		}
	}
	return id, path
}

func completedSessionTurn(se *Session) (string, bool) {
	if se.Agent != "codex" {
		return lastCompletedTurn(se.TranscriptPath, se.InFlightSince)
	}
	file, err := os.Open(se.TranscriptPath)
	if err != nil {
		return "", false
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 64<<20)
	var answer string
	var completed bool
	for scanner.Scan() {
		var e struct {
			Type, Timestamp string
			Payload         struct {
				Type, Message        string
				LastAssistantMessage string `json:"last_agent_message"`
			}
		}
		if json.Unmarshal(scanner.Bytes(), &e) != nil || e.Type != "event_msg" || protocol.ParseTime(e.Timestamp).Unix() < se.InFlightSince {
			continue
		}
		switch e.Payload.Type {
		case "agent_message":
			answer = e.Payload.Message
		case "task_complete", "turn_complete":
			answer = orStr(e.Payload.LastAssistantMessage, answer)
			completed = true
		}
	}
	return answer, completed
}

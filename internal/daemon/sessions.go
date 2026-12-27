package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// CLISessionID is the device's cli pseudo-session (§8.3).
const CLISessionID = "cli"

// hookPayload is the subset of Claude/Codex hook JSON we use.
type hookPayload struct {
	SessionID            string `json:"session_id"`
	TranscriptPath       string `json:"transcript_path"`
	Cwd                  string `json:"cwd"`
	Source               string `json:"source"`
	LastAssistantMessage string `json:"last_assistant_message"`
	StopHookActive       bool   `json:"stop_hook_active"`
	Prompt               string `json:"prompt"`
}

// handleSessionEvent applies one hook event (§6.4).
func (d *Daemon) handleSessionEvent(req sockapi.Request) *sockapi.Response {
	req.Event, req.Payload = normalizeEvent(req.Agent, req.Event, req.Payload)
	var p hookPayload
	_ = json.Unmarshal(req.Payload, &p)
	if req.Caller.Run != "" {
		// Hooks inside daemon-started headless runs report nothing (§6.4).
		return &sockapi.Response{OK: true}
	}
	if p.SessionID == "" {
		p.SessionID = req.Caller.SessionID
	}
	if p.SessionID == "" {
		return errResp("bad_event", "hook payload has no session_id")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now().Unix()
	pid := req.Caller.AgentPID
	// A visible spawn's first hook joins it before anything else (§6.5 step 0).
	if js := d.findJoin(req, p); js != nil {
		d.join(js, p.SessionID, pid, p.TranscriptPath)
	}
	se := d.sessions[p.SessionID]
	var switchTo string
	if se != nil {
		d.logf("event %s %s session=%s state=%s in_flight=%s turn_started=%v hook_time=%d text=%q",
			req.Agent, req.Event, se.Name, se.State, se.InFlight, se.TurnStarted, req.HookTime, trunc(p.LastAssistantMessage, 300))
	} else {
		d.logf("event %s %s new session %s", req.Agent, req.Event, p.SessionID)
	}

	switch req.Event {
	case "SessionStart":
		if se != nil && p.Source == "compact" {
			se.TranscriptPath = orStr(p.TranscriptPath, se.TranscriptPath)
			break
		}
		// One live session per agent pid (§6.3).
		var inherit string
		var carry *Session // a visible pane's fields move to the new conversation
		if pid > 0 {
			if prev := d.liveByPID(pid); prev != nil && prev.SessionID != p.SessionID {
				if prev.Visible {
					c := *prev
					carry = &c
					d.clearVisible(prev)
					prev.SpawnToken = ""
				}
				d.endLive(prev)
				if p.Source == "clear" {
					// The new conversation keeps the address; the old one is renamed.
					inherit = prev.Name
					prev.Name = d.uniqueName(config.Normalize(prev.Name, 27, "session")+"-"+shortID(prev.SessionID), prev.SessionID)
					_ = d.st.saveSession(prev)
				}
			}
		}
		if se == nil {
			se = d.register(req.Agent, p.SessionID, p.Cwd, "interactive")
			if inherit != "" {
				se.Name = d.uniqueName(inherit, se.SessionID)
			}
		} else if se.State == StateRunningHeadless {
			d.preemptHeadless(se)
		}
		if se.State == StateForgotten {
			se.State = StateIdle
			se.ForgottenAt = 0
		}
		if !se.live() {
			se.State = StateIdle
		}
		if carry != nil {
			se.Visible, se.TmuxSocket, se.TmuxPane, se.TmuxPanePID, se.TmuxName, se.SpawnToken =
				true, carry.TmuxSocket, carry.TmuxPane, carry.TmuxPanePID, carry.TmuxName, carry.SpawnToken
		}
		se.AgentPID = pid
		se.TranscriptPath = orStr(p.TranscriptPath, se.TranscriptPath)
		if p.Cwd != "" {
			se.Cwd = p.Cwd
		}
		if !se.Visible {
			se.TmuxSocket, se.TmuxPane = parseTmux(req.Tmux), req.TmuxPan
		}
		se.AgentHome = req.AgentHome
		if fi, err := os.Stat(se.TranscriptPath); err == nil {
			se.TranscriptOff = fi.Size()
		}
	case "UserPromptSubmit":
		se = d.ensure(se, req, p)
		forward := switchFor(se, p.Prompt)
		// Hooks run as separate processes and can arrive out of order under
		// load; a turn start older than the last applied turn end is stale.
		if req.HookTime > 0 && req.HookTime < se.LastEndHook {
			d.logf("session %s: ignoring stale UserPromptSubmit", se.Name)
			break
		}
		// The same hook registered twice fires two turn starts microseconds
		// apart, sometimes out of order: the second is not a new turn.
		if req.HookTime > 0 && se.LastStartHook > 0 && se.LastStartHook > se.LastEndHook &&
			abs64(req.HookTime-se.LastStartHook) < int64(dupHookWindow) {
			d.logf("session %s: ignoring duplicate UserPromptSubmit", se.Name)
			break // a duplicate never forwards a /switch prompt either
		}
		switchTo = forward
		se.LastStartHook = req.HookTime
		if d.paused[se.SessionID] {
			delete(d.paused, se.SessionID) // the same turn, going on
		} else if se.InFlight != "" {
			if !se.TurnStarted {
				se.TurnStarted = true
			} else {
				d.turnEnded(se, "")
			}
		}
		se.State = StateBusy
		se.BusySince = now
		se.AgentPID = orInt(pid, se.AgentPID)
	case "Stop", "StopFailure", "Interrupt":
		se = d.ensure(se, req, p)
		delete(d.paused, se.SessionID)
		if req.HookTime > 0 && req.HookTime < se.LastStartHook {
			// A turn end from before the latest turn start: the newer turn is
			// still running. Use its text only for a message handed over earlier.
			if se.InFlight != "" && req.HookTime/1e9 >= se.InFlightSince-1 && req.Event == "Stop" {
				d.turnEnded(se, p.LastAssistantMessage)
			}
			d.logf("session %s: stale %s ignored for state", se.Name, req.Event)
			break
		}
		if req.HookTime > se.LastEndHook {
			se.LastEndHook = req.HookTime
		}
		text := p.LastAssistantMessage
		if req.Event != "Stop" {
			text = ""
		}
		if se.InFlight != "" {
			d.turnEnded(se, text)
		}
		se.State = StateIdle
		se.BusySince = 0
		if req.Event == "Stop" && profile(se.Agent).stopHook {
			if m := d.nextDeliverable(se); m != nil {
				// stop-hook adapter: reserve, let the hook print, commit on "printed" (§7.3).
				m.ReservedUntil = now + 10
				_ = d.st.putMsg(m)
				se.LastActivity = now
				_ = d.st.saveSession(se)
				return &sockapi.Response{OK: true, Block: d.wrapFor(se.Agent, &m.Env), BlockID: m.ID, SessionID: se.SessionID}
			}
		}
	case "Pause":
		// The model stopped but the turn goes on by itself later (agy, background commands).
		se = d.ensure(se, req, p)
		d.paused[se.SessionID] = true
	case "SessionEnd":
		if se != nil {
			d.endLive(se)
		}
	default:
		return &sockapi.Response{OK: true}
	}
	if se != nil {
		se.LastActivity = now
		if req.AgentHome != "" {
			se.AgentHome = req.AgentHome
		}
		_ = d.st.saveSession(se)
		d.syncSession(se)
	}
	d.poke()
	return &sockapi.Response{OK: true, SessionID: p.SessionID, Switch: switchTo}
}

// handlePrinted commits a stop-hook hand-over.
func (d *Daemon) handlePrinted(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.st.getMsg(req.ID, "in")
	if m == nil || m.Status != protocol.StAtDevice {
		return &sockapi.Response{OK: true}
	}
	se := d.sessions[m.Party]
	if se == nil {
		return &sockapi.Response{OK: true}
	}
	// A stop-hook delivery fires no turn-start hook in Claude and Codex (S5), so
	// the turn has started; Gemini fires BeforeAgent again for it.
	d.handOver(se, m, !profile(se.Agent).stopHookRefiresStart)
	return &sockapi.Response{OK: true}
}

func (d *Daemon) ensure(se *Session, req sockapi.Request, p hookPayload) *Session {
	if se != nil {
		if !se.live() && se.State != StateRunningHeadless {
			se.State = StateIdle
		}
		return se
	}
	se = d.register(req.Agent, p.SessionID, p.Cwd, "interactive")
	se.AgentPID = req.Caller.AgentPID
	se.TranscriptPath = p.TranscriptPath
	se.TmuxSocket, se.TmuxPane = parseTmux(req.Tmux), req.TmuxPan
	se.AgentHome = req.AgentHome
	return se
}

// register creates a new session record.
func (d *Daemon) register(agent, sessionID, cwd, origin string) *Session {
	now := d.now().Unix()
	se := &Session{SessionID: sessionID, Agent: agent, Cwd: cwd, Origin: origin, State: StateIdle, Created: now, LastActivity: now}
	se.Name = d.uniqueName(config.Normalize(filepath.Base(cwd), 36, "session"), sessionID)
	d.sessions[sessionID] = se
	_ = d.st.saveSession(se)
	return se
}

// uniqueName returns base, or base-2, base-3… if taken on this device.
func (d *Daemon) uniqueName(base, self string) string {
	if base == CLISessionID {
		base = "cli-session"
	}
	taken := func(n string) bool {
		for _, s := range d.sessions {
			if s.SessionID != self && s.State != StateForgotten && s.Name == n {
				return true
			}
		}
		return false
	}
	if !taken(base) {
		return base
	}
	for i := 2; ; i++ {
		n := fmt.Sprintf("%s-%d", base, i)
		if !taken(n) {
			return n
		}
	}
}

func shortID(id string) string {
	id = strings.ReplaceAll(id, "-", "")
	if len(id) > 8 {
		id = id[:8]
	}
	return strings.ToLower(id)
}

// endLive handles a live session ending: dormant or forgotten (§6.3, §7.6).
func (d *Daemon) endLive(se *Session) {
	if se.InFlight != "" {
		d.failInFlight(se, protocol.SessionGone, "session ended")
	}
	d.killVisible(se) // remain-on-exit keeps the pane (§7.9 step 5)
	se.AgentPID = 0
	se.BusySince = 0
	if d.pol.Get().ResumeDormant {
		se.State = StateDormant
	} else {
		d.forget(se, "session ended")
	}
	_ = d.st.saveSession(se)
	d.syncSession(se)
}

// forget moves a session to forgotten and fails its inbox (§7.6).
func (d *Daemon) forget(se *Session, why string) {
	socket, pane, name, visible := se.TmuxSocket, se.TmuxPane, se.TmuxName, se.Visible
	if visible {
		defer d.tmux.kill(socket, pane, name)
		d.clearVisible(se)
	}
	if se.InFlight != "" {
		d.failInFlight(se, protocol.SessionGone, why)
	}
	for _, m := range d.st.queryMsgs(`dir='in' AND party=? AND status=?`, se.SessionID, protocol.StAtDevice) {
		d.failIn(m, protocol.SessionGone, why)
	}
	se.State = StateForgotten
	se.ForgottenAt = d.now().Unix()
	d.st.dropThreadsFor(se.SessionID)
	se.AgentPID = 0
	_ = d.st.saveSession(se)
	d.syncSession(se)
}

func (d *Daemon) liveByPID(pid int) *Session {
	if pid <= 0 {
		return nil
	}
	for _, s := range d.sessions {
		if s.AgentPID == pid && s.live() {
			return s
		}
	}
	return nil
}

// caller resolves who is asking (§6.5). Returns nil for the cli pseudo-session.
func (d *Daemon) caller(c sockapi.Caller) *Session {
	if c.Strict {
		return d.strictCaller(c)
	}
	if c.SessionID != "" {
		if se := d.sessions[c.SessionID]; se != nil {
			return se
		}
	}
	if se := d.liveByPID(c.AgentPID); se != nil {
		return se
	}
	// An MCP process in a visible spawn that has not joined yet (§6.5 step 0).
	if c.SpawnToken != "" {
		for _, se := range d.sessions {
			if se.State == StateStarting && se.SpawnToken == c.SpawnToken {
				return se
			}
		}
	}
	return nil
}

// strictCaller follows the agent CLI precedence. The caller holds mu.
func (d *Daemon) strictCaller(c sockapi.Caller) *Session {
	if c.SpawnToken != "" {
		for _, se := range d.sessions {
			if se.State == StateStarting && se.SpawnToken == c.SpawnToken {
				return se
			}
		}
	}
	if c.SessionID != "" {
		if se := d.sessions[c.SessionID]; se != nil && se.State != StateForgotten && se.SessionID != CLISessionID {
			return se
		}
		return nil
	}
	var match *Session
	for _, se := range d.sessions {
		if c.AgentPID > 0 && se.AgentPID == c.AgentPID && se.live() && se.SessionID != CLISessionID {
			if match != nil {
				return nil
			}
			match = se
		}
	}
	return match
}

func (d *Daemon) selfParty(se *Session) protocol.Party {
	p := protocol.Party{UserID: d.cfg.UserID, Login: d.cfg.Login, Machine: d.cfg.Machine}
	if se == nil {
		p.Session, p.SessionID = CLISessionID, CLISessionID
	} else {
		p.Session, p.SessionID = se.Name, se.SessionID
	}
	return p
}

// resolveLocal finds a local session by session id, name or @ref.
func (d *Daemon) resolveLocal(sessionID, ref string) (*Session, string) {
	if sessionID != "" {
		if se := d.sessions[sessionID]; se != nil && se.State != StateForgotten {
			return se, ""
		}
		if ref == "" {
			return nil, protocol.NoSuchSession
		}
	}
	if strings.HasPrefix(ref, "@") {
		var found []*Session
		for _, s := range d.sessions {
			if s.State != StateForgotten && protocol.RefMatchesID(ref, s.SessionID) {
				found = append(found, s)
			}
		}
		switch len(found) {
		case 0:
			return nil, protocol.NoSuchSession
		case 1:
			return found[0], ""
		}
		return nil, protocol.AmbiguousSession
	}
	for _, s := range d.sessions {
		if s.State != StateForgotten && s.Name == ref {
			return s, ""
		}
	}
	return nil, protocol.NoSuchSession
}

// availableAdapters lists adapters usable for a session right now (§7.3).
func (d *Daemon) availableAdapters(se *Session) []string {
	var out []string
	switch se.State {
	case StateIdle, StateBusy:
		if sub := d.subs[se.AgentPID]; sub != nil && sub.channel && d.interfaceFor(se.Agent) != "cli" {
			if se.Agent == "claude" {
				out = append(out, "claude-channel")
			} else {
				out = append(out, se.Agent+"-push")
			}
		}
		if profile(se.Agent).queue {
			out = append(out, se.Agent+"-queue")
		}
		if se.TmuxPane != "" {
			out = append(out, "tmux")
		}
		if profile(se.Agent).stopHook {
			out = append(out, "stop-hook")
		}
	case StateDormant:
		if d.pol.Get().ResumeDormant {
			out = append(out, se.Agent+"-resume")
		}
	}
	return out
}

func (d *Daemon) info(se *Session) protocol.SessionInfo {
	return protocol.SessionInfo{
		Login: d.cfg.Login, Machine: d.cfg.Machine, Name: se.Name, SessionID: se.SessionID, Agent: se.Agent,
		State: se.State, Cwd: se.Cwd, Adapters: d.availableAdapters(se),
		LastActivity: time.Unix(se.LastActivity, 0).UTC().Format(time.RFC3339), DeviceOnline: true,
	}
}

func (d *Daemon) localInfos() []protocol.SessionInfo {
	var out []protocol.SessionInfo
	for _, s := range d.sessions {
		if s.State != StateForgotten {
			out = append(out, d.info(s))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// syncSession tells the hub about a session change. Caller holds mu.
func (d *Daemon) syncSession(se *Session) {
	if d.transport == nil || profile(se.Agent).noTools {
		return // agy sessions are local-only (D31)
	}
	if se.State == StateForgotten {
		d.transport.SyncSessions(false, nil, []string{se.SessionID})
		return
	}
	d.transport.SyncSessions(false, []protocol.SessionInfo{d.info(se)}, nil)
}

// SnapshotSessions returns all non-forgotten sessions (for a full hub sync).
func (d *Daemon) SnapshotSessions() []protocol.SessionInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []protocol.SessionInfo
	for _, i := range d.localInfos() {
		if !profile(i.Agent).noTools { // agy sessions are local-only (D31)
			out = append(out, i)
		}
	}
	return out
}

func (d *Daemon) handleSessions(req sockapi.Request) *sockapi.Response {
	if req.Name != "" {
		d.mu.Lock()
		defer d.mu.Unlock()
		a, err := protocol.ParseAddress(req.Name)
		if err != nil {
			return errResp("bad_address", err.Error())
		}
		se, why := d.resolveLocal("", a.Ref)
		if se == nil {
			return errResp(why, "no session "+req.Name+" on this device")
		}
		return &sockapi.Response{OK: true, Local: d.localSession(se)}
	}
	d.mu.Lock()
	var visible []string
	for _, se := range d.sessions {
		if se.Visible {
			visible = append(visible, se.SessionID)
		}
	}
	local := d.localInfos()
	t := d.transport
	d.mu.Unlock()
	resp := &sockapi.Response{OK: true, Sessions: local, Visible: visible}
	if t != nil {
		if remote, err := t.QuerySessions(5 * time.Second); err == nil {
			for _, s := range remote {
				if s.Machine != d.cfg.Machine {
					resp.Sessions = append(resp.Sessions, s)
				}
			}
		} else {
			resp.HubState = "unreachable"
		}
	}
	if req.Machine != "" {
		var f []protocol.SessionInfo
		for _, s := range resp.Sessions {
			if s.Machine == req.Machine {
				f = append(f, s)
			}
		}
		resp.Sessions = f
	}
	return resp
}

func (d *Daemon) handleSetName(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	se := d.caller(req.Caller)
	if se == nil {
		return errResp("no_session", "this process is not in a registered session (run `intercom setup` to install hooks)")
	}
	name := strings.ToLower(req.Name)
	if !protocol.ValidName(name) || name == CLISessionID {
		return errResp("bad_name", "invalid session name")
	}
	if d.uniqueName(name, se.SessionID) != name {
		return errResp("name_taken", "a session on this device already has that name")
	}
	se.Name = name
	_ = d.st.saveSession(se)
	d.syncSession(se)
	return &sockapi.Response{OK: true, Address: d.selfParty(se).FullAddress()}
}

func (d *Daemon) handleWhoami(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	se := d.caller(req.Caller)
	if req.Caller.Strict && se == nil {
		return unresolvedAgent()
	}
	resp := &sockapi.Response{OK: true, Address: d.selfParty(se).FullAddress(), Login: d.cfg.Login, Hub: d.cfg.HubURL}
	if se != nil {
		resp.SessionID = se.SessionID
	}
	if d.transport != nil {
		resp.HubState = d.transport.State()
	} else if d.cfg.SignedIn() {
		resp.HubState = "disconnected"
	} else {
		resp.HubState = "not signed in"
	}
	return resp
}

func (d *Daemon) handleForget(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	a, err := protocol.ParseAddress(req.Name)
	if err != nil {
		return errResp("bad_address", err.Error())
	}
	se, why := d.resolveLocal("", a.Ref)
	if se == nil {
		return errResp(why, "no such session on this device")
	}
	d.forget(se, "forgotten by user")
	return &sockapi.Response{OK: true}
}

func (d *Daemon) handleReload() *sockapi.Response {
	d.mu.Lock()
	if cfg, err := config.Load(); err == nil {
		d.cfg = cfg
	}
	d.mu.Unlock()
	go d.RestartTransport()
	return &sockapi.Response{OK: true}
}

// checkLiveness treats dead agent pids as SessionEnd (§6.6).
func (d *Daemon) checkLiveness() {
	for _, se := range d.sessions {
		if se.live() && se.AgentPID > 0 && !pidAlive(se.AgentPID) {
			d.logf("session %s (%s): agent pid %d gone", se.Name, se.SessionID, se.AgentPID)
			d.endLive(se)
		}
	}
	// policy: resume_dormant switched off → forget dormant sessions (§6.3).
	if !d.pol.Get().ResumeDormant {
		for _, se := range d.sessions {
			if se.State == StateDormant {
				d.forget(se, "resume_dormant disabled")
			}
		}
	}
	cut := d.now().Add(-14 * 24 * time.Hour).Unix()
	for id, se := range d.sessions {
		if se.State == StateDormant && se.LastActivity < cut {
			d.forget(se, "dormant for 14 days")
		}
		if se.State == StateForgotten && se.ForgottenAt > 0 && se.ForgottenAt < d.now().Add(-7*24*time.Hour).Unix() {
			delete(d.sessions, id)
			_ = d.st.deleteSession(id)
		}
	}
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// tailTranscripts detects Claude interrupts, which fire no Stop hook (§6.4, S5).
func (d *Daemon) tailTranscripts() {
	for _, se := range d.sessions {
		if se.State != StateBusy || !profile(se.Agent).transcriptTail || se.TranscriptPath == "" {
			continue
		}
		interrupted, off := scanForInterrupt(se.TranscriptPath, se.TranscriptOff, se.BusySince)
		se.TranscriptOff = off
		if interrupted {
			d.logf("session %s: interrupt detected in transcript", se.Name)
			if se.InFlight != "" {
				d.turnEnded(se, "")
			}
			se.State = StateIdle
			se.BusySince = 0
			_ = d.st.saveSession(se)
			d.poke()
		}
	}
}

type transcriptEntry struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func entryText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// scanForInterrupt reads new transcript lines from off and reports an
// interrupt marker newer than since (unix seconds).
func scanForInterrupt(path string, off, since int64) (bool, int64) {
	f, err := os.Open(path)
	if err != nil {
		return false, off
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return false, off
	}
	r := bufio.NewReader(f)
	found := false
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // partial line: re-read next time
		}
		off += int64(len(line))
		var e transcriptEntry
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		if e.Type == "user" && strings.HasPrefix(entryText(e.Message.Content), "[Request interrupted by user") {
			if protocol.ParseTime(e.Timestamp).Unix() >= since-1 {
				found = true
			}
		}
	}
	return found, off
}

// lastCompletedTurn finds the final assistant text of a turn completed after
// since (used by restart reconciliation, §6.6).
func lastCompletedTurn(path string, since int64) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 64*1024*1024)
	var lastText string
	var done bool
	for sc.Scan() {
		var e transcriptEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		ts := protocol.ParseTime(e.Timestamp).Unix()
		if ts < since {
			continue
		}
		if e.Type == "assistant" {
			if t := entryText(e.Message.Content); t != "" {
				lastText = t
			}
		}
		if e.Type == "system" && e.Subtype == "turn_duration" {
			done = true
		}
	}
	return lastText, done
}

// reconcileOnStart re-checks state after a daemon restart (§6.6).
func (d *Daemon) reconcileOnStart() {
	for _, se := range d.sessions {
		switch {
		case se.State == StateStarting:
			d.reconcileStarting(se)
		case se.State == StateRunningHeadless:
			se.State = StateDormant
			if se.InFlight != "" {
				d.failInFlight(se, protocol.AdapterError, "daemon restarted during headless run")
			}
		case se.live() && !pidAlive(se.AgentPID):
			d.endLive(se)
		case se.live() && se.InFlight != "":
			if text, ok := lastCompletedTurn(se.TranscriptPath, se.InFlightSince); ok {
				d.turnEnded(se, text)
				se.State = StateIdle
			}
		}
		_ = d.st.saveSession(se)
	}
}

// dupHookWindow: turn starts closer than this, with no turn end between, are one turn.
const dupHookWindow = 100 * time.Millisecond

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func orInt(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

// parseTmux extracts the server socket from $TMUX ("<socket>,<pid>,<session>").
func parseTmux(env string) string {
	if env == "" {
		return ""
	}
	if i := strings.IndexByte(env, ','); i > 0 {
		return env[:i]
	}
	return env
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

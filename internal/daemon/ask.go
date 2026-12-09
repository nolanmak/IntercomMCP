package daemon

import (
	"strings"
	"sync"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// askTargets maps an ask target to an agent and model backend (§8.5, D29).
var askTargets = map[string]struct{ agent, model string }{
	"claude": {"claude", ""},
	"codex":  {"codex", ""},
	"google": {"agy", ""},
	"glm":    {"codex", "glm"},
}

// AskTargets lists the ask targets in a stable order.
func AskTargets() []string { return []string{"claude", "codex", "google", "glm"} }

var askLocks sync.Map // thread key -> *sync.Mutex (serialize asks per thread)

func askLock(key string) *sync.Mutex {
	m, _ := askLocks.LoadOrStore(key, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// handleAsk runs `intercom ask` (§8.5): one conversation per (caller, target, folder).
func (d *Daemon) handleAsk(req sockapi.Request) *sockapi.Response {
	t, ok := askTargets[strings.ToLower(req.Target)]
	if !ok {
		return errResp("bad_target", "unknown target "+req.Target+"; use one of "+strings.Join(AskTargets(), ", "))
	}
	target := strings.ToLower(req.Target)
	d.mu.Lock()
	caller := d.caller(req.Caller)
	if caller == nil && (req.Caller.SessionID != "" || req.Caller.SpawnToken != "" || req.Caller.AgentPID > 0) {
		d.mu.Unlock()
		return errResp("no_session", "this agent process has no intercom session (are its hooks installed? run intercom setup)")
	}
	callerKey, cwd := "cli", req.Cwd
	if req.Name != "" {
		callerKey = "cli:" + req.Name
	}
	if caller != nil {
		callerKey, cwd = caller.SessionID, caller.Cwd
	}
	d.mu.Unlock()
	if cwd == "" {
		return errResp("bad_request", "no folder to run in")
	}
	key := callerKey + "\x00" + target + "\x00" + cwd
	lk := askLock(key)
	lk.Lock()
	id, f := d.askSend(caller, callerKey, target, t.agent, t.model, realOrSelf(cwd), req)
	lk.Unlock()
	if f != nil {
		return errResp(f.Reason, failText(f))
	}
	d.waitTerminal(id, clampWait(req.WaitS))
	resp := d.viewResp(id)
	if !d.pol.Get().ResumeDormant {
		resp.Info = map[string]any{"no_memory": true}
	}
	return resp
}

// askSend resumes the thread's session or spawns one, and queues the prompt.
func (d *Daemon) askSend(caller *Session, callerKey, target, agent, model, cwd string, req sockapi.Request) (string, *protocol.Failure) {
	d.mu.Lock()
	defer d.mu.Unlock()
	pol := d.pol.Get()
	if msg := pol.CheckDelivery(policyTarget(&Session{Cwd: cwd})); msg != "" {
		return "", &protocol.Failure{Reason: protocol.RejectedByPolicy, Detail: msg}
	}
	if model != "" {
		if f := checkModel(&protocol.Spawn{Agent: agent, Model: model}); f != nil {
			return "", f
		}
	}
	now := d.now().Unix()
	sessionID, historyOff := d.st.thread(callerKey, target, cwd)
	se := d.sessions[sessionID]
	if req.New || se == nil || se.State == StateForgotten {
		se, historyOff = nil, 0
	}
	mode := ""
	body := req.Prompt
	if req.SwitchAsk && caller != nil && caller.Agent == "claude" {
		history, nextOffset := renderSwitchHistory(caller.TranscriptPath, historyOff)
		historyOff = nextOffset
		if history != "" {
			body = "Prior conversation in Claude (context):\n" + history + "\n\nCurrent user request:\n" + body
		}
		if agent == "codex" || agent == "agy" {
			mode = switchPermissionMode(caller.PermissionMode)
		}
	}
	from := d.selfParty(caller)
	env := &protocol.Envelope{V: protocol.Version, ID: protocol.NewID(), Kind: protocol.KindPrompt, From: from,
		WantReply: true, TTLS: protocol.DefaultTTL, CreatedAt: protocol.Now(), Body: body}
	env.Thread = env.ID
	if caller != nil && caller.InFlight != "" {
		env.Thread, env.Hops = caller.HandlingThread, caller.HandlingHops+1
	}
	if se == nil {
		id := "pending-" + strings.TrimPrefix(protocol.NewID(), "msg_")
		if profile(agent).spawnIDKnown {
			id = newUUID()
		}
		se = d.register(agent, id, cwd, "spawned")
		se.State, se.Model = StateDormant, model
		_ = d.st.saveSession(se)
		env.Spawn = &protocol.Spawn{Agent: agent, Cwd: cwd, Model: model}
	}
	env.To = d.selfParty(se)
	out := &Msg{ID: env.ID, Dir: "out", Kind: env.Kind, Env: *env, Status: protocol.StAtDevice, Party: from.SessionID,
		Thread: env.Thread, WantReply: true, Wait: true, Expires: env.Expiry().Unix()}
	in := &Msg{ID: env.ID, Dir: "in", Kind: env.Kind, Env: *env, Status: protocol.StAtDevice, Party: se.SessionID,
		Thread: env.Thread, WantReply: true, Expires: env.Expiry().Unix()}
	if env.Spawn != nil {
		out.Spawned = env.To.FullAddress()
	}
	if err := d.st.queueAsk(out, in, callerKey, target, cwd, now, historyOff, mode); err != nil {
		if env.Spawn != nil {
			delete(d.sessions, se.SessionID)
			_ = d.st.deleteSession(se.SessionID)
		}
		return "", &protocol.Failure{Reason: protocol.AdapterError, Detail: err.Error()}
	}
	if env.Spawn != nil {
		d.emitFor(se, sockapi.WatchEvent{Kind: "session.spawned", MsgID: env.ID, Thread: env.Thread, Peer: from.FullAddress(), Detail: "ask"})
	}
	d.emitParty(out.Party, sockapi.WatchEvent{Kind: "msg.sent", MsgID: env.ID, Thread: env.Thread, Peer: env.To.FullAddress(), Text: req.Prompt})
	d.poke()
	return env.ID, nil
}

// handleSwitch sets, shows or clears the caller session's switch target (D32).
// The answer's Address is the target now in effect ("" = none).
func (d *Daemon) handleSwitch(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	se := d.caller(req.Caller)
	if se == nil {
		return errResp("no_session", "switch works inside an agent session")
	}
	if !profile(se.Agent).promptHook {
		return errResp("unsupported", "/switch isn't available in "+se.Agent+" sessions yet; use intercom ask")
	}
	target := strings.ToLower(strings.TrimSpace(req.Target))
	switch {
	case target == "":
	case target == "back":
		se.SwitchTo = ""
	default:
		t, ok := askTargets[target]
		if !ok {
			return errResp("bad_target", "unknown target "+req.Target+"; use one of "+strings.Join(AskTargets(), ", ")+" or back")
		}
		if t.agent == se.Agent && t.model == se.Model {
			se.SwitchTo = "" // switching to yourself means back
		} else {
			se.SwitchTo = target
		}
	}
	_ = d.st.saveSession(se)
	return &sockapi.Response{OK: true, Address: se.SwitchTo}
}

// switchFor says whether a UserPromptSubmit should be forwarded (D32): only the
// user's own typed messages, never /switch commands, intercom deliveries or our
// own hand-over. Caller holds mu; call before the event changes the slot.
func switchFor(se *Session, prompt string) string {
	if se == nil || se.SwitchTo == "" {
		return ""
	}
	p := strings.TrimSpace(prompt)
	if strings.HasPrefix(p, "/switch") || strings.HasPrefix(p, "<intercom-message") {
		return ""
	}
	if se.InFlight != "" && !se.TurnStarted {
		return ""
	}
	return se.SwitchTo
}

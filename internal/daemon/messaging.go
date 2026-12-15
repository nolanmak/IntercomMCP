package daemon

import (
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

const (
	maxHops         = 8
	senderLimit     = 30 // prompts per sender session per 10 min (§7.7)
	receiverLimit   = 60 // prompts per receiver session per 10 min
	replyGrace      = 120 * time.Second
	defaultWaitS    = 50
	maxWaitS        = 600
	truncSuffixTmpl = "\n…[truncated by intercom; full text in %s on %s]"
)

// ---------------------------------------------------------------- send

func (d *Daemon) handleSend(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	sender := d.caller(req.Caller)
	if req.Caller.Strict && sender == nil {
		d.mu.Unlock()
		return unresolvedAgent()
	}
	env, toLocal, fail := d.buildPrompt(sender, req)
	if fail != nil {
		d.mu.Unlock()
		return errResp(fail.Reason, failText(fail))
	}
	out := &Msg{ID: env.ID, Dir: "out", Kind: env.Kind, Env: *env, Status: protocol.StCreated,
		Party: env.From.SessionID, Thread: env.Thread, WantReply: env.WantReply, Wait: req.Wait,
		Expires: env.Expiry().Unix()}
	sent := sockapi.WatchEvent{Kind: "msg.sent", MsgID: env.ID, Thread: env.Thread, Peer: env.To.FullAddress(), Text: env.Body}
	if toLocal {
		_ = d.st.putMsg(out)
		d.emitParty(out.Party, sent)
		f := d.acceptInbound(env, false)
		if f != nil {
			d.setOutStatus(env.ID, protocol.StFailed, f, "")
		} else {
			d.setOutStatus(env.ID, protocol.StAtDevice, nil, "")
		}
	} else {
		out.ViaHub = true
		_ = d.st.putMsg(out)
		d.emitParty(out.Party, sent)
		d.flushOutbox()
	}
	d.mu.Unlock()
	if req.Wait {
		d.waitTerminal(env.ID, clampWait(req.WaitS))
	}
	return d.viewResp(env.ID)
}

func failText(f *protocol.Failure) string {
	if f.Detail != "" {
		return f.Reason + ": " + f.Detail
	}
	return f.Reason
}

func clampWait(s int) time.Duration {
	if s <= 0 {
		s = defaultWaitS
	}
	if s > maxWaitS {
		s = maxWaitS
	}
	return time.Duration(s) * time.Second
}

// buildPrompt validates a send and builds its envelope. Caller holds mu.
func (d *Daemon) buildPrompt(sender *Session, req sockapi.Request) (*protocol.Envelope, bool, *protocol.Failure) {
	if len(req.Prompt) > protocol.MaxBody {
		return nil, false, &protocol.Failure{Reason: protocol.TooLarge, Detail: "prompt is over 32 KiB"}
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, false, &protocol.Failure{Reason: "bad_request", Detail: "empty prompt"}
	}
	ttl := req.TTLS
	if ttl == 0 {
		ttl = protocol.DefaultTTL
	}
	if ttl < protocol.MinTTL || ttl > protocol.MaxTTL {
		return nil, false, &protocol.Failure{Reason: "bad_request", Detail: "ttl out of range"}
	}
	want := true
	if req.WantReply != nil {
		want = *req.WantReply
	}
	env := &protocol.Envelope{V: protocol.Version, ID: protocol.NewID(), Kind: protocol.KindPrompt,
		From: d.selfParty(sender), WantReply: want, TTLS: ttl, CreatedAt: protocol.Now(), Body: req.Prompt}
	env.Thread = env.ID
	if sender != nil && sender.InFlight != "" {
		env.Hops = sender.HandlingHops + 1
		env.Thread = orStr(sender.HandlingThread, env.ID)
	}
	if env.Hops > maxHops {
		return nil, false, &protocol.Failure{Reason: protocol.HopLimit, Detail: "message chain is longer than 8 hops"}
	}
	cut := d.now().Add(-10 * time.Minute).Unix()
	if n := d.st.count(`dir='out' AND kind='prompt' AND party=? AND created>=?`, env.From.SessionID, cut); n >= senderLimit {
		return nil, false, &protocol.Failure{Reason: protocol.RateLimited, Detail: "sender"}
	}

	if req.Spawn != nil {
		login, machine, err := protocol.ParseDevice(req.To)
		if err != nil {
			return nil, false, &protocol.Failure{Reason: "bad_address", Detail: err.Error()}
		}
		if f := d.checkLogin(login); f != nil {
			return nil, false, f
		}
		if req.Spawn.Visible && machine != "" && machine != d.cfg.Machine {
			return nil, false, &protocol.Failure{Reason: protocol.RejectedByPolicy, Detail: "visible spawn is same-device only"}
		}
		if _, ok := agents[req.Spawn.Agent]; !ok {
			return nil, false, &protocol.Failure{Reason: "bad_request", Detail: "spawn agent must be one of " + strings.Join(AgentNames(), ", ")}
		}
		env.Spawn = req.Spawn
		env.To = protocol.Party{Login: d.cfg.Login, Machine: orStr(machine, d.cfg.Machine)}
		return env, env.To.Machine == d.cfg.Machine, nil
	}

	a, err := protocol.ParseAddress(req.To)
	if err != nil {
		return nil, false, &protocol.Failure{Reason: "bad_address", Detail: err.Error()}
	}
	if f := d.checkLogin(a.Login); f != nil {
		return nil, false, f
	}
	env.To = protocol.Party{Login: d.cfg.Login, Machine: orStr(a.Machine, d.cfg.Machine), Session: a.Ref}
	if env.To.Machine == d.cfg.Machine {
		se, why := d.resolveLocal("", a.Ref)
		if se == nil {
			return nil, false, &protocol.Failure{Reason: why}
		}
		env.To.Session, env.To.SessionID = se.Name, se.SessionID
		return env, true, nil
	}
	if d.transport == nil {
		return nil, false, &protocol.Failure{Reason: "not_signed_in", Detail: "this device is not connected to a hub; run `intercom login`"}
	}
	return env, false, nil
}

func (d *Daemon) checkLogin(login string) *protocol.Failure {
	if login != "" && login != d.cfg.Login {
		return &protocol.Failure{Reason: protocol.RejectedCrossUser, Detail: "v1 only delivers between your own devices"}
	}
	return nil
}

// ---------------------------------------------------------------- inbound

// AcceptFromHub is called by the transport for an envelope from the hub. It
// returns nil when the hub may be acked (accepted, duplicate, or rejected with
// a status already reported).
func (d *Daemon) AcceptFromHub(env *protocol.Envelope) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if f := d.acceptInbound(env, true); f != nil {
		d.reportStatus(env, protocol.StFailed, f, "")
	}
}

// acceptInbound puts an envelope addressed to this device into a session
// inbox, or applies a reply. Caller holds mu. Returns a failure to report.
func (d *Daemon) acceptInbound(env *protocol.Envelope, viaHub bool) *protocol.Failure {
	if err := env.Validate(); err != nil {
		return &protocol.Failure{Reason: protocol.TooLarge, Detail: err.Error()}
	}
	if d.st.getMsg(env.ID, "in") != nil {
		return nil // duplicate (D18)
	}
	if viaHub && env.From.UserID != d.cfg.UserID {
		return &protocol.Failure{Reason: protocol.RejectedCrossUser}
	}
	if env.Kind == protocol.KindReply {
		d.replyArrived(env)
		return nil
	}
	pol := d.pol.Get()
	var se *Session
	if env.Spawn != nil && env.Spawn.Model != "" {
		if f := checkModel(env.Spawn); f != nil {
			return f
		}
	}
	if env.Spawn != nil && env.Spawn.Visible {
		return d.acceptVisible(env, viaHub)
	}
	if env.Spawn != nil {
		cwd, err := pol.CheckSpawn(env.Spawn.Cwd)
		if err != nil {
			reason := protocol.RejectedByPolicy
			if strings.HasPrefix(err.Error(), "spawn_failed") {
				reason = protocol.SpawnFailed
			}
			return &protocol.Failure{Reason: reason, Detail: err.Error()}
		}
		id := protocol.NewID()
		if profile(env.Spawn.Agent).spawnIDKnown {
			id = newUUID()
		} else {
			id = "pending-" + strings.TrimPrefix(id, "msg_")
		}
		se = d.register(env.Spawn.Agent, id, cwd, "spawned")
		se.State = StateDormant
		se.Model = env.Spawn.Model
		_ = d.st.saveSession(se)
		d.emitFor(se, sockapi.WatchEvent{Kind: "session.spawned", MsgID: env.ID, Thread: env.Thread, Peer: env.From.FullAddress(), Detail: "headless"})
	} else {
		var why string
		se, why = d.resolveLocal(env.To.SessionID, env.To.Session)
		if se == nil {
			return &protocol.Failure{Reason: why}
		}
		if msg := pol.CheckDelivery(policyTarget(se)); msg != "" {
			return &protocol.Failure{Reason: protocol.RejectedByPolicy, Detail: msg}
		}
		cut := d.now().Add(-10 * time.Minute).Unix()
		if n := d.st.count(`dir='in' AND kind='prompt' AND party=? AND created>=?`, se.SessionID, cut); n >= receiverLimit {
			return &protocol.Failure{Reason: protocol.RateLimited, Detail: "receiver"}
		}
		if d.waitingInThread(se.SessionID, env.Thread) {
			return &protocol.Failure{Reason: protocol.WouldDeadlock, Detail: "the target is waiting on a message in this thread; answer it with reply instead"}
		}
	}
	m := &Msg{ID: env.ID, Dir: "in", Kind: env.Kind, Env: *env, Status: protocol.StAtDevice, Party: se.SessionID,
		Thread: env.Thread, WantReply: env.WantReply, ViaHub: viaHub, Expires: env.Expiry().Unix()}
	_ = d.st.putMsg(m)
	if env.Spawn != nil {
		d.reportStatus(env, protocol.StAtDevice, nil, d.selfParty(se).FullAddress())
	} else if viaHub {
		// at_device for hub-routed messages is reported by the hub on our ack.
	}
	d.poke()
	return nil
}

// waitingInThread: the session has a non-terminal prompt it sent with wait in thread (§7.7).
func (d *Daemon) waitingInThread(sessionID, thread string) bool {
	if thread == "" {
		return false
	}
	for _, m := range d.st.queryMsgs(`dir='out' AND kind='prompt' AND party=? AND thread=? AND wait=1`, sessionID, thread) {
		if !protocol.Terminal(m.Status, m.WantReply) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- delivery

// nextDeliverable returns the oldest message the session can take now.
func (d *Daemon) nextDeliverable(se *Session) *Msg {
	if se.InFlight != "" {
		return nil
	}
	now := d.now().Unix()
	for _, m := range d.st.queryMsgs(`dir='in' AND party=? AND status=? ORDER BY created, id`, se.SessionID, protocol.StAtDevice) {
		if m.Expires > 0 && now >= m.Expires {
			d.expireIn(m)
			continue
		}
		if m.NotBefore > now || m.ReservedUntil > now {
			continue
		}
		if msg := d.pol.Get().CheckDelivery(policyTarget(se)); msg != "" {
			d.failIn(m, protocol.RejectedByPolicy, msg)
			continue
		}
		return m
	}
	return nil
}

// deliverAll tries to hand a message to every session that can take one. Caller holds mu.
func (d *Daemon) deliverAll() {
	pol := d.pol.Get()
	for _, se := range d.sessions {
		if se.InFlight != "" {
			continue
		}
		switch se.State {
		case StateIdle, StateDormant:
		default:
			continue
		}
		m := d.nextDeliverable(se)
		if m == nil {
			continue
		}
		if se.State == StateDormant {
			if !pol.ResumeDormant && m.Env.Spawn == nil {
				continue
			}
			// A closed Codex TUI often leaves its thread loaded in Codex's
			// app-server, which then owns it (headless resume fails with
			// "already has an active writer"); codex queue reaches it there.
			// Only for sessions that ran interactively: a headless-only thread isn't
			// loaded in an app-server, and codex queue would accept it and never run it.
			if profile(se.Agent).queue && m.Env.Spawn == nil && !strings.HasPrefix(se.SessionID, "pending-") && se.Origin != "spawned" {
				if err := d.runQueue(se, d.wrapFor(se.Agent, &m.Env)); err == nil {
					se.State = StateIdle
					d.handOver(se, m, false)
					continue
				}
			}
			if len(d.headless) >= pol.MaxHeadless {
				continue
			}
			if err := d.startHeadless(d, se, m, m.Env.Spawn); err != nil {
				d.adapterFailed(m, err)
				continue
			}
			d.handOver(se, m, true)
			se.State = StateRunningHeadless
			_ = d.st.saveSession(se)
			d.runStarted(se, m)
			continue
		}
		// idle live session: push adapters in order (§7.3).
		text := d.wrapFor(se.Agent, &m.Env)
		switch {
		case d.subs[se.AgentPID] != nil && d.subs[se.AgentPID].channel && d.interfaceFor(se.Agent) != "cli":
			sub := d.subs[se.AgentPID]
			m.ReservedUntil = d.now().Unix() + 10
			_ = d.st.putMsg(m)
			sub.pending[m.ID] = true
			if err := sub.enc.Encode(sockapi.Event{Op: "deliver", ID: m.ID, Content: text, Sender: m.Env.From.FullAddress(), SessionID: se.SessionID}); err != nil {
				delete(sub.pending, m.ID)
				sub.conn.Close()
			}
		case profile(se.Agent).queue:
			if err := d.runQueue(se, text); err != nil {
				d.adapterFailed(m, err)
				continue
			}
			d.handOver(se, m, false)
		case se.TmuxPane != "":
			if err := d.runTmux(se.TmuxSocket, se.TmuxPane, text); err != nil {
				d.adapterFailed(m, err)
				continue
			}
			d.handOver(se, m, false)
		default:
			// Only stop-hook can reach this session, at its next turn end.
		}
	}
}

func (d *Daemon) adapterFailed(m *Msg, err error) {
	m.Attempts++
	d.logf("delivery of %s failed (attempt %d): %v", m.ID, m.Attempts, err)
	if m.Attempts >= 3 {
		d.failIn(m, protocol.AdapterError, err.Error())
		return
	}
	m.NotBefore = d.now().Add(30 * time.Second).Unix()
	_ = d.st.putMsg(m)
}

// handOver commits a delivery (§7.3): set the in-flight slot and state in one step.
func (d *Daemon) handOver(se *Session, m *Msg, turnStarted bool) {
	d.logf("hand-over %s -> %s (turn_started=%v)", m.ID, se.Name, turnStarted)
	now := d.now().Unix()
	se.InFlight, se.InFlightSince, se.TurnStarted = m.ID, now, turnStarted
	se.HandlingHops, se.HandlingThread = m.Env.Hops, m.Thread
	if se.live() {
		se.State = StateBusy
		se.BusySince = now
	}
	se.LastActivity = now
	m.Status, m.ReservedUntil = protocol.StDelivered, 0
	_ = d.st.putMsg(m)
	_ = d.st.saveSession(se)
	if m.Kind == protocol.KindPrompt {
		d.emitFor(se, sockapi.WatchEvent{Kind: "msg.received", MsgID: m.ID, Thread: m.Thread, Peer: m.Env.From.FullAddress(), Text: m.Env.Body})
		d.reportStatus(&m.Env, protocol.StDelivered, nil, "")
	} else if out := d.st.getMsg(m.Env.InReplyTo, "out"); out != nil {
		// A reply delivered into its sender session: nothing to report.
		_ = out
	}
	d.syncSession(se)
}

// turnEnded handles the end of the turn handling the in-flight message (§7.4–7.5).
func (d *Daemon) turnEnded(se *Session, text string) {
	d.logf("turn ended %s in_flight=%s text=%q", se.Name, se.InFlight, trunc(text, 40))
	id := se.InFlight
	se.InFlight, se.TurnStarted, se.InFlightSince = "", false, 0
	_ = d.st.saveSession(se)
	if id == "" {
		return
	}
	m := d.st.getMsg(id, "in")
	if m == nil || m.Status != protocol.StDelivered {
		return
	}
	if m.Kind != protocol.KindPrompt || !m.WantReply {
		m.Status = protocol.StReplied
		_ = d.st.putMsg(m)
		return
	}
	if m.RepliedExplicit {
		return
	}
	if strings.TrimSpace(text) == "" {
		d.failIn(m, protocol.TurnEndedWithoutReply, "")
		return
	}
	d.sendReply(se, m, "[auto-reply: final message of the turn]\n"+text, false)
}

// failInFlight fails the session's in-flight message and clears the slot.
func (d *Daemon) failInFlight(se *Session, reason, detail string) {
	id := se.InFlight
	se.InFlight, se.TurnStarted, se.InFlightSince = "", false, 0
	if m := d.st.getMsg(id, "in"); m != nil && !protocol.Terminal(m.Status, true) {
		d.failIn(m, reason, detail)
	}
}

func (d *Daemon) failIn(m *Msg, reason, detail string) {
	m.Status, m.FailReason, m.FailDetail = protocol.StFailed, reason, detail
	_ = d.st.putMsg(m)
	if m.Kind == protocol.KindPrompt {
		d.emitParty(m.Party, sockapi.WatchEvent{Kind: "msg.failed", MsgID: m.ID, Thread: m.Thread, Peer: m.Env.From.FullAddress(), Detail: reason})
		d.reportStatus(&m.Env, protocol.StFailed, &protocol.Failure{Reason: reason, Detail: detail}, "")
	}
}

func (d *Daemon) expireIn(m *Msg) {
	m.Status = protocol.StExpired
	_ = d.st.putMsg(m)
	if m.Kind == protocol.KindPrompt {
		d.emitParty(m.Party, sockapi.WatchEvent{Kind: "msg.failed", MsgID: m.ID, Thread: m.Thread, Peer: m.Env.From.FullAddress(), Detail: "expired"})
		d.reportStatus(&m.Env, protocol.StExpired, nil, "")
	}
}

// ---------------------------------------------------------------- replies

func (d *Daemon) handleReply(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	se := d.caller(req.Caller)
	if se == nil {
		return errResp("no_session", "this process is not in a registered session (run `intercom setup` to install hooks)")
	}
	if req.Caller.Strict && se.State == StateStarting {
		return errResp("not_ready", "the visible session has not joined yet")
	}
	id := orStr(req.ID, se.InFlight)
	if id == "" {
		return errResp("no_message", "no message to reply to: pass message_id")
	}
	m := d.st.getMsg(id, "in")
	if m == nil || m.Party != se.SessionID || m.Kind != protocol.KindPrompt {
		return errResp("no_message", "that message was not delivered to this session")
	}
	if !m.WantReply {
		return errResp("no_reply_wanted", "the sender did not ask for a reply")
	}
	if m.RepliedExplicit || m.Status == protocol.StReplied {
		return errResp("already_replied", "this message already has a reply")
	}
	if m.Status != protocol.StDelivered {
		return errResp("not_delivered", "that message is "+m.Status)
	}
	d.sendReply(se, m, req.Text, true)
	return &sockapi.Response{OK: true}
}

// sendReply sends a reply to an inbound prompt (§7.5). Caller holds mu.
func (d *Daemon) sendReply(se *Session, m *Msg, text string, explicit bool) {
	if len(text) > protocol.MaxBody {
		suffix := strings.Replace(strings.Replace(truncSuffixTmpl, "%s", orStr(se.TranscriptPath, "the transcript"), 1), "%s", d.cfg.Machine, 1)
		text = text[:protocol.MaxBody-len(suffix)] + suffix
	}
	env := &protocol.Envelope{V: protocol.Version, ID: protocol.NewID(), Kind: protocol.KindReply,
		From: d.selfParty(se), To: m.Env.From, InReplyTo: m.ID, Thread: m.Thread, Hops: m.Env.Hops,
		WantReply: false, TTLS: protocol.DefaultTTL, CreatedAt: protocol.Now(), Body: text}
	m.Status, m.RepliedExplicit = protocol.StReplied, explicit
	_ = d.st.putMsg(m)
	d.emitFor(se, sockapi.WatchEvent{Kind: "reply.sent", MsgID: m.ID, Thread: m.Thread, Peer: m.Env.From.FullAddress(), Text: text})
	if env.To.Machine == d.cfg.Machine && (env.To.UserID == d.cfg.UserID || !m.ViaHub) {
		d.replyArrived(env)
		return
	}
	out := &Msg{ID: env.ID, Dir: "out", Kind: env.Kind, Env: *env, Status: protocol.StCreated, Party: se.SessionID,
		Thread: env.Thread, ViaHub: true, Expires: env.Expiry().Unix()}
	_ = d.st.putMsg(out)
	d.flushOutbox()
}

// replyArrived applies a reply to the prompt this device sent (§7.5). Caller holds mu.
func (d *Daemon) replyArrived(env *protocol.Envelope) {
	out := d.st.getMsg(env.InReplyTo, "out")
	if out == nil {
		return
	}
	if !protocol.Advances(out.Status, protocol.StReplied) && out.Status != protocol.StDelivered {
		if out.Status == protocol.StReplied {
			return
		}
	}
	out.Status, out.Reply = protocol.StReplied, env.Body
	_ = d.st.putMsg(out)
	d.emitParty(out.Party, sockapi.WatchEvent{Kind: "reply.received", MsgID: out.ID, Thread: out.Thread, Peer: env.From.FullAddress(), Text: env.Body})
	d.notify(out.ID)
	// Deliver into the original sender session if it is live and nobody collects it (table in §7.5).
	se := d.sessions[out.Party]
	if se == nil || out.Party == CLISessionID || !se.live() {
		return
	}
	if d.blockedOn(out.ID) || d.st.isAsk(out.ID) {
		return // ask replies are kept for status/await only (§8.5)
	}
	in := &Msg{ID: env.ID, Dir: "in", Kind: protocol.KindReply, Env: *env, Status: protocol.StAtDevice, Party: se.SessionID,
		Thread: env.Thread, NotBefore: d.now().Add(replyGrace).Unix(), Expires: env.Expiry().Unix()}
	_ = d.st.putMsg(in)
}

// collectReply removes a pending reply delivery once an await returned it.
func (d *Daemon) collectReply(promptID string) {
	for _, m := range d.st.queryMsgs(`dir='in' AND kind='reply' AND status=?`, protocol.StAtDevice) {
		if m.Env.InReplyTo == promptID {
			m.Status = protocol.StReplied
			_ = d.st.putMsg(m)
		}
	}
}

// ---------------------------------------------------------------- status

// setOutStatus moves an outbound message forward (D13). Caller holds mu.
func (d *Daemon) setOutStatus(id, status string, f *protocol.Failure, spawned string) {
	out := d.st.getMsg(id, "out")
	if out == nil {
		return
	}
	if spawned != "" {
		out.Spawned = spawned
	}
	if !protocol.Advances(out.Status, status) {
		_ = d.st.putMsg(out)
		return
	}
	if out.Status == protocol.StDelivered && !out.WantReply {
		return
	}
	out.Status = status
	if f != nil {
		out.FailReason, out.FailDetail = f.Reason, f.Detail
	}
	_ = d.st.putMsg(out)
	switch status {
	case protocol.StFailed:
		d.emitParty(out.Party, sockapi.WatchEvent{Kind: "msg.failed", MsgID: id, Thread: out.Thread, Peer: out.Env.To.FullAddress(), Detail: out.FailReason})
	case protocol.StExpired:
		d.emitParty(out.Party, sockapi.WatchEvent{Kind: "msg.failed", MsgID: id, Thread: out.Thread, Peer: out.Env.To.FullAddress(), Detail: "expired"})
	}
	d.notify(id)
}

// ApplyStatus is called by the transport for a status frame from the hub.
func (d *Daemon) ApplyStatus(id, status string, f *protocol.Failure, spawned string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.setOutStatus(id, status, f, spawned)
}

// reportStatus tells the sender of env about a status change. Caller holds mu.
func (d *Daemon) reportStatus(env *protocol.Envelope, status string, f *protocol.Failure, spawned string) {
	if env.From.Machine == d.cfg.Machine && (env.From.UserID == d.cfg.UserID) {
		d.setOutStatus(env.ID, status, f, spawned)
		return
	}
	if d.transport != nil {
		_ = d.transport.SendStatus(env.From, env.ID, status, f, spawned)
	}
}

func (d *Daemon) view(id string) *sockapi.MessageView {
	out := d.st.getMsg(id, "out")
	if out == nil {
		return nil
	}
	v := &sockapi.MessageView{ID: id, Status: out.Status, Done: protocol.Terminal(out.Status, out.WantReply),
		Reply: out.Reply, SpawnedAddress: out.Spawned, To: out.Env.To.FullAddress()}
	if out.FailReason != "" {
		v.Failure = &protocol.Failure{Reason: out.FailReason, Detail: out.FailDetail}
	}
	if sp := out.Env.Spawn; sp != nil && sp.Visible && out.Spawned != "" && v.Failure == nil {
		v.Attach = "intercom attach " + out.Spawned[strings.LastIndex(out.Spawned, "/")+1:]
	}
	return v
}

func (d *Daemon) viewResp(id string) *sockapi.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	v := d.view(id)
	if v == nil {
		return errResp("no_message", "unknown message id")
	}
	if v.Status == protocol.StReplied {
		d.collectReply(id)
	}
	return &sockapi.Response{OK: true, Message: v}
}

func (d *Daemon) waitTerminal(id string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		d.mu.Lock()
		v := d.view(id)
		d.mu.Unlock()
		if v == nil || v.Done {
			return
		}
		left := time.Until(deadline)
		if left <= 0 {
			return
		}
		d.waitFor(id, left)
	}
}

func (d *Daemon) handleAwait(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	ok := d.st.getMsg(req.ID, "out") != nil
	d.mu.Unlock()
	if !ok {
		return errResp("no_message", "unknown message id")
	}
	d.waitTerminal(req.ID, clampWait(req.WaitS))
	return d.viewWithActivity(req.ID)
}

func (d *Daemon) handleStatus(req sockapi.Request) *sockapi.Response { return d.viewResp(req.ID) }

func (d *Daemon) handlePeek(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	defer d.mu.Unlock()
	se := d.caller(req.Caller)
	if !req.Caller.Strict && req.Name != "" {
		a, err := protocol.ParseAddress(req.Name)
		if err != nil {
			return errResp("bad_address", err.Error())
		}
		se, _ = d.resolveLocal("", a.Ref)
	}
	if se == nil {
		return errResp("no_session", "no session (run inside an agent session or name one)")
	}
	if req.Caller.Strict && se.State == StateStarting {
		return errResp("not_ready", "the visible session has not joined yet")
	}
	resp := &sockapi.Response{OK: true}
	for _, m := range d.st.queryMsgs(`dir='in' AND party=? AND status=? ORDER BY created, id`, se.SessionID, protocol.StAtDevice) {
		resp.Inbox = append(resp.Inbox, sockapi.InboxItem{ID: m.ID, From: m.Env.From.FullAddress(), Kind: m.Kind, Body: m.Env.Body, CreatedAt: m.Env.CreatedAt})
	}
	return resp
}

// ---------------------------------------------------------------- maintenance

// maintain runs watchdog, expiry and outbox retries. Caller holds mu.
func (d *Daemon) maintain() {
	pol := d.pol.Get()
	now := d.now()
	for _, se := range d.sessions {
		if se.State == StateStarting && now.Unix() >= se.SpawnDeadline {
			d.logf("visible spawn %s did not register by its deadline", se.Name)
			d.expireStarting(se)
		}
	}
	for _, se := range d.sessions {
		if se.InFlight != "" && se.live() && se.InFlightSince > 0 &&
			now.Sub(time.Unix(se.InFlightSince, 0)) > pol.TurnTimeoutD() {
			d.logf("session %s: turn watchdog fired for %s", se.Name, se.InFlight)
			d.failInFlight(se, protocol.TurnTimeout, "")
			_ = d.st.saveSession(se)
		}
	}
	// Sender-side backstop expiry (§8.2).
	for _, m := range d.st.queryMsgs(`dir='out' AND kind='prompt' AND status IN (?,?,?,?)`, protocol.StCreated, protocol.StSent, protocol.StStoredAtHub, protocol.StAtDevice) {
		if now.After(protocol.ParseTime(m.Env.CreatedAt).Add(time.Duration(m.Env.TTLS)*time.Second + 5*time.Minute)) {
			d.setOutStatus(m.ID, protocol.StExpired, nil, "")
		}
	}
}

// flushOutbox sends unacked hub-routed messages (§7.10). Caller holds mu.
func (d *Daemon) flushOutbox() {
	if d.transport == nil {
		return
	}
	for _, m := range d.st.queryMsgs(`dir='out' AND via_hub=1 AND hub_acked=0 AND status IN (?,?) ORDER BY created, id`, protocol.StCreated, protocol.StSent) {
		env := m.Env
		if err := d.transport.SendEnvelope(&env); err != nil {
			return
		}
		if m.Status == protocol.StCreated {
			m.Status = protocol.StSent
			_ = d.st.putMsg(m)
		}
	}
}

// FlushOutbox is called by the transport after (re)connecting.
func (d *Daemon) FlushOutbox() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.flushOutbox()
}

// HubAcked marks an outbox entry stored at the hub.
func (d *Daemon) HubAcked(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.st.getMsg(id, "out")
	if m == nil {
		return
	}
	m.HubAcked = true
	_ = d.st.putMsg(m)
	if m.Kind == protocol.KindPrompt {
		d.setOutStatus(id, protocol.StStoredAtHub, nil, "")
	}
}

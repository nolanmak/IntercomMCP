package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

const askTargets = "claude, codex, google, glm"

func askTarget(target string) (agent, model string) {
	switch target {
	case "claude", "codex":
		return target, ""
	case "google":
		return "agy", ""
	case "glm":
		return "codex", "glm"
	}
	return "", ""
}

func askWait(seconds int) time.Duration {
	if seconds <= 0 {
		seconds = 600
	}
	return time.Duration(min(seconds, 840)) * time.Second
}

// askCaller resolves visible spawns before environment IDs or the agent PID.
// Caller holds mu.
func (d *Daemon) askCaller(c sockapi.Caller) *Session {
	if c.SpawnToken != "" {
		for _, se := range d.sessions {
			if se.SpawnToken == c.SpawnToken && (se.live() || se.State == StateStarting) {
				return se
			}
		}
	}
	if se := d.caller(c); se != nil && se.State != StateForgotten {
		return se
	}
	return nil
}

func (d *Daemon) handleAskSwitch(req sockapi.Request) *sockapi.Response {
	d.mu.Lock()
	resp := d.queueAskSwitch(req)
	d.mu.Unlock()
	if resp.Message == nil || !req.Wait {
		return resp
	}
	d.waitTerminal(resp.Message.ID, askWait(req.WaitS))
	result := d.viewResp(resp.Message.ID)
	result.NoMemory = resp.NoMemory
	return result
}

// queueAskSwitch updates the setting or queues an ask. Caller holds mu.
func (d *Daemon) queueAskSwitch(req sockapi.Request) *sockapi.Response {
	sender := d.askCaller(req.Caller)
	isSwitch := req.Op == sockapi.OpSwitch
	if sender == nil && (isSwitch || req.Caller != (sockapi.Caller{})) {
		return errResp("no_session", "no registered calling session")
	}
	if isSwitch && !profile(sender.Agent).promptHook {
		return errResp("unsupported_agent", sender.Agent+" does not support switching through a prompt hook")
	}
	target := req.To
	agent, model := askTarget(target)
	if isSwitch && !req.Wait && req.Prompt == "" {
		if target == "" {
			return &sockapi.Response{OK: true, SwitchTo: sender.SwitchTo}
		}
		if target == "back" || (target == sender.Agent && sender.Model == "" && model == "") {
			target = ""
		} else if agent == "" {
			return errResp("bad_request", "target must be one of "+askTargets+", back")
		}
		updated := *sender
		updated.SwitchTo = target
		if err := d.st.saveSession(&updated); err != nil {
			return errResp("state_error", err.Error())
		}
		sender.SwitchTo = target
		return &sockapi.Response{OK: true, SwitchTo: target}
	}
	if agent == "" {
		return errResp("bad_request", "target must be one of "+askTargets)
	}
	cwd := req.Cwd
	if sender != nil {
		cwd = sender.Cwd
	}
	if !filepath.IsAbs(cwd) {
		return errResp("bad_request", "the caller has no absolute working directory")
	}
	spawn := &protocol.Spawn{Agent: agent, Model: model, Cwd: cwd}
	env, _, fail := d.buildPrompt(sender, sockapi.Request{Spawn: spawn, Prompt: req.Prompt})
	if fail != nil {
		return errResp(fail.Reason, failText(fail))
	}
	pol := d.pol.Get()
	key := askThread{caller: env.From.SessionID, target: target, cwd: cwd}
	now := d.now()
	var se *Session
	if pol.ResumeDormant && !req.New {
		se = d.sessions[d.st.askThreadSession(key, now.Add(-14*24*time.Hour).Unix())]
		if se != nil && se.State == StateForgotten {
			se = nil
		}
	}
	fresh := se == nil
	if fresh {
		dir, err := os.Stat(cwd)
		if err == nil && !dir.IsDir() {
			err = errors.New("working directory is not a directory")
		}
		if err != nil {
			return errResp(protocol.SpawnFailed, err.Error())
		}
		id := "pending-" + strings.TrimPrefix(protocol.NewID(), "msg_")
		if profile(agent).spawnIDKnown {
			id = newUUID()
		}
		se = d.newSession(agent, id, cwd, "spawned")
		se.State, se.Model, se.AskSpawn = StateDormant, model, env.ID
	} else {
		env.Spawn = nil
	}
	if msg := pol.CheckDelivery(policyTarget(se)); msg != "" {
		return errResp(protocol.RejectedByPolicy, msg)
	}
	if fresh && model != "" {
		if fail := checkModel(spawn); fail != nil {
			return errResp(fail.Reason, failText(fail))
		}
	}
	if d.st.count(`dir='in' AND kind='prompt' AND party=? AND created>=?`, se.SessionID, now.Add(-10*time.Minute).Unix()) >= receiverLimit {
		return errResp(protocol.RateLimited, "receiver")
	}
	if d.waitingInThread(se.SessionID, env.Thread) {
		return errResp(protocol.WouldDeadlock, "the target is waiting on a message in this thread")
	}
	env.To = d.selfParty(se)
	out := &Msg{ID: env.ID, Dir: "out", Kind: env.Kind, Env: *env, Status: protocol.StAtDevice,
		Party: env.From.SessionID, Thread: env.Thread, WantReply: true, Wait: true, Expires: env.Expiry().Unix()}
	in := *out
	in.Dir, in.Party, in.Wait = "in", se.SessionID, false
	if err := d.st.queueAsk(key, se, fresh, pol.ResumeDormant, now.Unix(), out, &in); err != nil {
		return errResp("state_error", fmt.Sprintf("could not queue ask: %v", err))
	}
	d.emitParty(out.Party, sockapi.WatchEvent{Kind: "msg.sent", MsgID: env.ID, Thread: env.Thread, Peer: env.To.FullAddress(), Text: env.Body})
	if fresh {
		d.sessions[se.SessionID] = se
		d.emitFor(se, sockapi.WatchEvent{Kind: "session.spawned", MsgID: env.ID, Thread: env.Thread, Peer: env.From.FullAddress(), Detail: "headless"})
	}
	d.poke()
	return &sockapi.Response{OK: true, Message: d.view(env.ID), NoMemory: !pol.ResumeDormant}
}

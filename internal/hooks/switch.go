package hooks

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// switchAskTimeout keeps the ask under the 900 s hook timeout setup installs.
const switchAskTimeout = 840 * time.Second

// switchOutput is the UserPromptSubmit output that makes the session's agent
// print another agent's reply as its answer (D32, spike S10).
func switchOutput(target, reply, failure, pendingID string, activity []string) []byte {
	var ctx string
	switch {
	case pendingID != "":
		ctx = fmt.Sprintf("[intercom /switch] The user is talking to %s in this session. Their message was sent to %s, which hasn't answered yet. Print exactly this line and nothing else: %s is still working (id %s); run intercom await %s", target, target, target, pendingID, pendingID)
	case failure != "":
		ctx = fmt.Sprintf("[intercom /switch] The user is talking to %s in this session. Their message was sent to %s but it failed. Print exactly this line and nothing else: %s failed: %s", target, target, target, failure)
	case len(activity) > 0:
		ctx = fmt.Sprintf("[intercom /switch] The user is talking to %s in this session. Their message was sent to %s, which did some work and replied. Print, verbatim and in this order: first the line \"%s:\", then the activity lines below inside a code block, then the reply. Nothing else. Do not answer the message yourself and do not use tools.\n\nactivity:\n%s\n\n%s reply:\n%s", target, target, target, strings.Join(activity, "\n"), target, reply)
	default:
		ctx = fmt.Sprintf("[intercom /switch] The user is talking to %s in this session. Their message was sent to %s, and its reply is below. Print the reply verbatim, starting with \"%s: \", and nothing else. Do not answer the message yourself and do not use tools.\n\n%s reply:\n%s", target, target, target, target, reply)
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "UserPromptSubmit", "additionalContext": ctx}})
	return b
}

// runSwitch forwards a typed prompt to the session's switch target and returns
// the hook output. It may take up to switchAskTimeout.
func runSwitch(sessionID, target, prompt, transcript, mode string) []byte {
	resp, err := sockapi.Call(sockapi.Request{Op: sockapi.OpAsk, Caller: sockapi.Caller{SessionID: sessionID},
		Target: target, Prompt: prompt, WaitS: 50, Handoff: true, Transcript: transcript, PermissionMode: mode}, 90*time.Second)
	if err != nil {
		return switchOutput(target, "", err.Error(), "", nil)
	}
	if !resp.OK {
		return switchOutput(target, "", resp.Error, "", nil)
	}
	v, activity := resp.Message, resp.Activity
	deadline := time.Now().Add(switchAskTimeout)
	for !v.Done && time.Now().Before(deadline) {
		r, err := sockapi.Call(sockapi.Request{Op: sockapi.OpAwait, ID: v.ID, WaitS: 50}, 70*time.Second)
		if err != nil || !r.OK {
			break
		}
		v, activity = r.Message, r.Activity
	}
	switch {
	case !v.Done:
		return switchOutput(target, "", "", v.ID, nil)
	case v.Failure != nil:
		return switchOutput(target, "", v.Failure.Reason, "", nil)
	}
	return switchOutput(target, strings.TrimSpace(strings.TrimPrefix(v.Reply, "[auto-reply: final message of the turn]\n")), "", "", activity)
}

// parseDollarSwitch reads a Codex "$switch <target> [message]" prompt (Codex
// rejects custom slash commands, so $switch is a skill and the hook acts on it).
func parseDollarSwitch(prompt string) (target, msg string, ok bool) {
	p := strings.TrimSpace(prompt)
	if p != "$switch" && !strings.HasPrefix(p, "$switch ") {
		return "", "", false
	}
	f := strings.Fields(strings.TrimPrefix(p, "$switch"))
	if len(f) == 0 {
		return "", "", true
	}
	return f[0], strings.Join(f[1:], " "), true
}

func noteOutput(text string) []byte {
	ctx := "[intercom $switch] intercom already handled this. Print the text below verbatim and nothing else. Do not run any tools or intercom yourself.\n\n" + text
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "UserPromptSubmit", "additionalContext": ctx}})
	return b
}

// runDollarSwitch performs $switch from the hook, outside Codex's sandbox.
func runDollarSwitch(sessionID, target, msg, transcript string) []byte {
	if msg != "" && target != "back" {
		return runSwitch(sessionID, target, msg, transcript, "")
	}
	resp, err := sockapi.Call(sockapi.Request{Op: sockapi.OpSwitch, Caller: sockapi.Caller{SessionID: sessionID}, Target: target}, 10*time.Second)
	switch {
	case err != nil:
		return noteOutput("switch failed: " + err.Error())
	case !resp.OK:
		return noteOutput("switch failed: " + resp.Error)
	case resp.Address != "":
		return noteOutput(fmt.Sprintf("Now talking to %s. Type normally; replies show as \"%s: …\". $switch back to return.", resp.Address, resp.Address))
	case target == "":
		return noteOutput("Not switched: messages go to this session's own agent. $switch <claude|codex|google|glm> to change.")
	}
	return noteOutput("Back: messages go to this session's own agent again.")
}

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

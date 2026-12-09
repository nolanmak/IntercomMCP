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
func switchOutput(target, reply, failure, pendingID, activity string) []byte {
	var ctx string
	switch {
	case pendingID != "":
		ctx = fmt.Sprintf("[intercom /switch] The user is talking to %s in this session. Their message was sent to %s, which hasn't answered yet. Print exactly this line and nothing else: %s is still working (id %s); run intercom await %s", target, target, target, pendingID, pendingID)
	case failure != "":
		ctx = fmt.Sprintf("[intercom /switch] The user is talking to %s in this session. Their message was sent to %s but it failed. Print exactly this line and nothing else: %s failed: %s", target, target, target, failure)
	default:
		ctx = fmt.Sprintf("[intercom /switch] The user is talking to %s in this session. Their message was sent to %s. Print the reply verbatim, starting with \"%s: \".", target, target, target)
		if activity != "" {
			ctx += " Then print the activity block verbatim."
		}
		ctx += " Do not answer the message yourself and do not use tools. Print nothing else."
		ctx += fmt.Sprintf("\n\n%s reply:\n%s", target, reply)
		if activity != "" {
			ctx += "\n\n" + activity
		}
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "UserPromptSubmit", "additionalContext": ctx}})
	return b
}

// runSwitch forwards a typed prompt to the session's switch target and returns
// the hook output. It may take up to switchAskTimeout.
func runSwitch(sessionID, target, prompt string) []byte {
	resp, err := sockapi.Call(sockapi.Request{Op: sockapi.OpAsk, Caller: sockapi.Caller{SessionID: sessionID},
		Target: target, Prompt: prompt, WaitS: 50, SwitchAsk: true}, 90*time.Second)
	if err != nil {
		return switchOutput(target, "", err.Error(), "", "")
	}
	if !resp.OK {
		return switchOutput(target, "", resp.Error, "", "")
	}
	v := resp.Message
	deadline := time.Now().Add(switchAskTimeout)
	for !v.Done && time.Now().Before(deadline) {
		r, err := sockapi.Call(sockapi.Request{Op: sockapi.OpAwait, ID: v.ID, WaitS: 50}, 70*time.Second)
		if err != nil || !r.OK {
			break
		}
		v = r.Message
	}
	switch {
	case !v.Done:
		return switchOutput(target, "", "", v.ID, "")
	case v.Failure != nil:
		return switchOutput(target, "", v.Failure.Reason, "", "")
	}
	return switchOutput(target, strings.TrimSpace(strings.TrimPrefix(v.Reply, "[auto-reply: final message of the turn]\n")), "", "", v.Activity)
}

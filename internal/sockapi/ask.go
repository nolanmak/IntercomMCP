package sockapi

import (
	"fmt"
	"strings"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
)

// AskOutput returns the text and CLI exit code for an ask or await response.
func AskOutput(target string, resp *Response, err error) (string, int) {
	if err != nil {
		return fmt.Sprintf("%s failed: %v", target, err), 1
	}
	if resp == nil {
		return fmt.Sprintf("%s failed: missing daemon response", target), 1
	}
	if !resp.OK {
		switch resp.Code {
		case "bad_request", "unsupported_agent":
			return resp.Error, 2
		case "no_session":
			return resp.Error, 4
		default:
			return fmt.Sprintf("%s failed: %s", target, resp.Error), 1
		}
	}
	m := resp.Message
	if m == nil {
		return fmt.Sprintf("%s failed: missing message status", target), 1
	}
	if m.Status == protocol.StReplied {
		reply := m.Reply
		if first, rest, ok := strings.Cut(reply, "\n"); ok && first == "[auto-reply: final message of the turn]" {
			reply = rest
		}
		return reply, 0
	}
	if !m.Done {
		return fmt.Sprintf("%s is still working (id %s); run intercom await %s", target, m.ID, m.ID), 3
	}
	reason := m.Status
	if m.Failure != nil {
		reason = m.Failure.Reason
		if m.Failure.Detail != "" {
			reason += ": " + m.Failure.Detail
		}
	}
	return fmt.Sprintf("%s failed: %s", target, reason), 1
}

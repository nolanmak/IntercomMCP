package hooks

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func TestSwitchHookOutput(t *testing.T) {
	for _, tt := range []struct {
		name, target, prompt, want string
		result                     *sockapi.Response
	}{
		{"set", "codex", "hello", "codex: hello back", &sockapi.Response{OK: true, Message: &sockapi.MessageView{Done: true, Status: protocol.StReplied, Reply: "[auto-reply: final message of the turn]\nhello back"}}},
		{"unset", "", "hello", "", nil},
		{"command", "codex", "/switch back", "", nil},
		{"delivery", "codex", "<intercom-message id=x>", "", nil},
		{"failed", "codex", "hello", "codex failed: rejected_by_policy", &sockapi.Response{Code: protocol.RejectedByPolicy, Error: protocol.RejectedByPolicy}},
		{"timeout", "codex", "hello", `codex is still working (id msg_x); /switch codex "status" or intercom await msg_x`, &sockapi.Response{OK: true, Message: &sockapi.MessageView{ID: "msg_x"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			payload, _ := json.Marshal(map[string]string{"prompt": tt.prompt, "session_id": "claude-id"})
			calls := 0
			run("claude", "UserPromptSubmit", bytes.NewReader(payload), &out, func(req sockapi.Request, timeout time.Duration) (*sockapi.Response, error) {
				calls++
				if calls == 1 && req.Op == sockapi.OpSessionEvent {
					return &sockapi.Response{OK: true, SessionID: "claude-id", SwitchTo: tt.target}, nil
				}
				if calls != 2 || tt.result == nil || req.Op != sockapi.OpAsk || req.To != tt.target ||
					req.Prompt != tt.prompt || req.Caller.SessionID != "claude-id" || req.WaitS != 840 || timeout <= 840*time.Second {
					t.Fatalf("unexpected call %+v (%s)", req, timeout)
				}
				return tt.result, nil
			})
			if tt.want == "" {
				if out.Len() != 0 || calls != 1 {
					t.Fatalf("expected silent turn-start only, got %s (%d calls)", &out, calls)
				}
				return
			}
			var got struct {
				HookSpecificOutput struct {
					HookEventName, AdditionalContext string
				}
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil ||
				got.HookSpecificOutput.HookEventName != "UserPromptSubmit" ||
				!strings.HasSuffix(got.HookSpecificOutput.AdditionalContext, tt.want) {
				t.Fatalf("unexpected hook output %s", &out)
			}
		})
	}
}

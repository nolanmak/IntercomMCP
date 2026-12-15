package cli

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func TestAgentResults(t *testing.T) {
	t.Setenv("INTERCOM_SESSION_ID", "session")
	reply := &sockapi.MessageView{ID: "msg_test", Done: true, Status: protocol.StReplied, Reply: "answer"}
	pending := &sockapi.MessageView{ID: "msg_test", Status: protocol.StAtDevice}
	for _, tc := range []struct {
		args   []string
		op     string
		result *sockapi.Response
		want   any
		exit   int
	}{
		{[]string{"sessions", "--machine", "air"}, sockapi.OpSessions, &sockapi.Response{HubState: "offline"}, map[string]any{"sessions": nil, "hub": "offline", "visible_session_ids": nil}, 0},
		{[]string{"send", "peer", "-"}, sockapi.OpSend, &sockapi.Response{Message: reply}, reply, 0},
		{[]string{"await", "msg_test", "--wait-s", "0"}, sockapi.OpAwait, &sockapi.Response{Message: pending}, pending, 3},
		{[]string{"reply", "-", "--id", "msg_test"}, sockapi.OpReply, &sockapi.Response{}, map[string]any{"ok": true}, 0},
		{[]string{"inbox"}, sockapi.OpPeekInbox, &sockapi.Response{}, map[string]any{"inbox": nil}, 0},
		{[]string{"name", "new"}, sockapi.OpSetName, &sockapi.Response{Address: "local/air/new"}, map[string]any{"address": "local/air/new", "hub": ""}, 0},
		{[]string{"whoami"}, sockapi.OpWhoami, &sockapi.Response{Address: "local/air/self", HubState: "offline"}, map[string]any{"address": "local/air/self", "hub": "offline"}, 0},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			var out bytes.Buffer
			tc.result.OK = true
			exit := runAgent(tc.args, strings.NewReader("from stdin"), &out, func(req sockapi.Request, _ time.Duration) (*sockapi.Response, error) {
				if req.Op != tc.op || req.Caller.SessionID != "session" {
					t.Fatalf("unexpected request: %+v", req)
				}
				switch req.Op {
				case sockapi.OpSessions:
					if req.Machine != "air" {
						t.Fatalf("unexpected request: %+v", req)
					}
				case sockapi.OpSend:
					if !req.Wait || req.WaitS != 50 || req.Prompt != "from stdin" {
						t.Fatalf("unexpected request: %+v", req)
					}
				case sockapi.OpAwait:
					if req.WaitS != 1 || req.ID != "msg_test" {
						t.Fatalf("unexpected request: %+v", req)
					}
				case sockapi.OpReply:
					if req.ID != "msg_test" || req.Text != "from stdin" {
						t.Fatalf("unexpected request: %+v", req)
					}
				case sockapi.OpPeekInbox:
					if req.Name != "" {
						t.Fatalf("unexpected request: %+v", req)
					}
				}
				return tc.result, nil
			})
			if exit != tc.exit {
				t.Fatalf("exit %d, want %d: %s", exit, tc.exit, &out)
			}
			want, _ := json.Marshal(tc.want)
			var gotObject, wantObject any
			if err := json.Unmarshal(out.Bytes(), &gotObject); err != nil {
				t.Fatal(err)
			}
			_ = json.Unmarshal(want, &wantObject)
			if !reflect.DeepEqual(gotObject, wantObject) {
				t.Fatalf("got %s, want %s", &out, want)
			}
		})
	}
}

func TestAgentUnresolved(t *testing.T) {
	t.Setenv("INTERCOM_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("INTERCOM_SPAWN", "")
	t.Setenv("INTERCOM_AGENT_PID", "")
	var out bytes.Buffer
	exit := runAgent([]string{"whoami"}, strings.NewReader(""), &out, func(sockapi.Request, time.Duration) (*sockapi.Response, error) {
		t.Fatal("unresolved caller reached the daemon")
		return nil, nil
	})
	if exit != 4 || !strings.Contains(out.String(), `"code":"no_session"`) {
		t.Fatalf("exit %d: %s", exit, &out)
	}
}

func TestAgentSendDeadlockError(t *testing.T) {
	t.Setenv("INTERCOM_SESSION_ID", "session")
	var out bytes.Buffer
	exit := runAgent([]string{"send", "peer", "question"}, strings.NewReader(""), &out, func(req sockapi.Request, _ time.Duration) (*sockapi.Response, error) {
		if !req.Wait {
			t.Fatal("send must wait by default")
		}
		return &sockapi.Response{OK: true, Message: &sockapi.MessageView{
			Done: true, Status: protocol.StFailed, Failure: &protocol.Failure{Reason: protocol.WouldDeadlock, Detail: "cycle"},
		}}, nil
	})
	if exit != 1 || out.String() != "{\"error\":{\"code\":\"would_deadlock\",\"message\":\"cycle\"}}\n" {
		t.Fatalf("exit %d: %s", exit, &out)
	}
}

func TestAgentSendNoWait(t *testing.T) {
	t.Setenv("INTERCOM_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-session")
	var out bytes.Buffer
	exit := runAgent([]string{"send", "", "--agent", "codex", "--no-wait", "--no-reply", "--wait-s", "900",
		"--spawn-agent", "claude", "--spawn-cwd", "/work", "--visible", "--spawn-model", "glm", "--", "-prompt"},
		strings.NewReader(""), &out, func(req sockapi.Request, _ time.Duration) (*sockapi.Response, error) {
			wantSpawn := protocol.Spawn{Agent: "claude", Cwd: "/work", Visible: true, Model: "glm"}
			if req.Wait || req.WaitS != 600 || req.WantReply == nil || *req.WantReply ||
				req.Spawn == nil || *req.Spawn != wantSpawn || req.Prompt != "-prompt" ||
				!req.Caller.Strict || req.Caller.SessionID != "claude-session" {
				t.Fatalf("unexpected request: %+v", req)
			}
			return &sockapi.Response{OK: true, Message: &sockapi.MessageView{ID: "msg_test", Status: protocol.StAtDevice}}, nil
		})
	if exit != 3 || !strings.Contains(out.String(), `"done":false`) {
		t.Fatalf("exit %d: %s", exit, &out)
	}
}

func TestAgentAwaitExpired(t *testing.T) {
	t.Setenv("INTERCOM_SESSION_ID", "session")
	var out bytes.Buffer
	exit := runAgent([]string{"await", "msg_test"}, strings.NewReader(""), &out, func(sockapi.Request, time.Duration) (*sockapi.Response, error) {
		return &sockapi.Response{OK: true, Message: &sockapi.MessageView{Done: true, Status: protocol.StExpired}}, nil
	})
	if exit != 1 || !strings.Contains(out.String(), `"code":"expired"`) {
		t.Fatalf("exit %d: %s", exit, &out)
	}
}

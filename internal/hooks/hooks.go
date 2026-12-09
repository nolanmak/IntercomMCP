// Package hooks implements `intercom hook <agent> <event>` (spec §6.4). A hook
// never fails the agent: it always exits 0, prints nothing except a Stop block
// decision, and gives up after 2 s if the daemon is unreachable.
package hooks

import (
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/procs"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// Run handles one hook invocation and returns the process exit code (always 0).
func Run(agent, event string, stdin io.Reader, stdout io.Writer) int {
	started := time.Now().UnixNano()
	payload, _ := io.ReadAll(io.LimitReader(stdin, 4<<20))
	if !json.Valid(payload) {
		payload = []byte("{}")
	}
	caller := sockapi.Caller{
		SessionID: os.Getenv("INTERCOM_SESSION_ID"),
		Run:       os.Getenv("INTERCOM_RUN"),
		AgentPID:  procs.AgentPID(agent),
		// Inside a visible spawn (§6.5 step 0).
		SpawnToken: os.Getenv("INTERCOM_SPAWN"),
	}
	if caller.SessionID == "" {
		switch agent {
		case "claude":
			caller.SessionID = os.Getenv("CLAUDE_CODE_SESSION_ID")
		case "gemini":
			caller.SessionID = os.Getenv("GEMINI_SESSION_ID")
		}
	}
	req := sockapi.Request{
		Op: sockapi.OpSessionEvent, Caller: caller, Agent: agent, Event: event, Payload: payload,
		Tmux: os.Getenv("TMUX"), TmuxPan: os.Getenv("TMUX_PANE"), AgentHome: os.Getenv("CODEX_HOME"), HookTime: started,
	}
	resp, err := sockapi.Call(req, 2*time.Second)
	if err == nil && resp != nil && resp.Switch != "" && event == "UserPromptSubmit" {
		// /switch (D32): the one hook that may wait (setup gives it 900 s).
		var p struct {
			Prompt         string `json:"prompt"`
			TranscriptPath string `json:"transcript_path"`
			PermissionMode string `json:"permission_mode"`
		}
		_ = json.Unmarshal(payload, &p)
		_, _ = stdout.Write(append(runSwitch(resp.SessionID, resp.Switch, p.Prompt, p.TranscriptPath, p.PermissionMode), '\n'))
		return 0
	}
	if err != nil || resp == nil || resp.Block == "" {
		return 0
	}
	out, _ := json.Marshal(map[string]string{"decision": "block", "reason": resp.Block})
	if _, err := stdout.Write(append(out, '\n')); err != nil {
		return 0
	}
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}
	_, _ = sockapi.Call(sockapi.Request{Op: sockapi.OpPrinted, ID: resp.BlockID}, 2*time.Second)
	return 0
}

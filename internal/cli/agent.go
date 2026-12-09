package cli

import (
	"encoding/json"
	"flag"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/mcp"
	"github.com/nolanmak/IntercomMCP/internal/procs"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func runAgent(args []string, stdin io.Reader, stdout io.Writer, call func(sockapi.Request, time.Duration) (*sockapi.Response, error)) int {
	out := json.NewEncoder(stdout)
	fail := func(exit int, code, message string) int {
		_ = out.Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
		return exit
	}
	cmd := first(args)
	fs := flag.NewFlagSet("agent "+cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	hint := fs.String("agent", "", "")
	var req sockapi.Request
	var waitS *int
	var noWait, noReply, visible *bool
	var spawnAgent, spawnCwd, spawnModel, id, machine *string
	var syntax string
	var operands int
	timeout := 10 * time.Second
	switch cmd {
	case "sessions":
		req.Op = sockapi.OpSessions
		machine = fs.String("machine", "", "")
	case "send":
		req.Op, operands, syntax = sockapi.OpSend, 2, " <to> <prompt|->"
		noWait = fs.Bool("no-wait", false, "")
		noReply = fs.Bool("no-reply", false, "")
		spawnAgent = fs.String("spawn-agent", "", "")
		spawnCwd = fs.String("spawn-cwd", "", "")
		spawnModel = fs.String("spawn-model", "", "")
		visible = fs.Bool("visible", false, "")
	case "await":
		req.Op, operands, syntax = sockapi.OpAwait, 1, " <id>"
	case "reply":
		req.Op, operands, syntax = sockapi.OpReply, 1, " <text|->"
		id = fs.String("id", "", "")
	case "inbox":
		req.Op = sockapi.OpPeekInbox
	case "name":
		req.Op, operands, syntax = sockapi.OpSetName, 1, " <new>"
	case "whoami":
		req.Op = sockapi.OpWhoami
	default:
		return fail(2, "usage", "usage: intercom agent <sessions|send|await|reply|inbox|name|whoami>")
	}
	if cmd == "send" || cmd == "await" {
		waitS = fs.Int("wait-s", 50, "")
		timeout = 620 * time.Second
	}

	flags, literal := args[1:], []string(nil)
	if end := slices.Index(flags, "--"); end >= 0 {
		flags, literal = flags[:end], flags[end+1:]
	}
	if err := fs.Parse(reorder(flags, map[string]bool{"no-reply": true, "no-wait": true, "visible": true})); err != nil {
		return fail(2, "usage", err.Error())
	}
	pos := append(fs.Args(), literal...)
	if len(pos) != operands {
		return fail(2, "usage", "usage: intercom agent "+cmd+syntax)
	}
	if *hint != "" && *hint != "claude" && *hint != "codex" {
		return fail(2, "usage", "--agent must be claude or codex")
	}
	if waitS != nil {
		req.WaitS = max(1, min(*waitS, 600))
	}

	text := ""
	switch cmd {
	case "sessions":
		req.Machine = *machine
	case "send":
		if (*spawnAgent == "") != (*spawnCwd == "") || ((*visible || *spawnModel != "") && *spawnAgent == "") {
			return fail(2, "usage", "--spawn-agent and --spawn-cwd go together; --visible and --spawn-model need both")
		}
		if *spawnAgent != "" {
			req.Spawn = &protocol.Spawn{Agent: *spawnAgent, Cwd: *spawnCwd, Visible: *visible, Model: *spawnModel}
		}
		wantReply := !*noReply
		req.To, text, req.Wait, req.WantReply = pos[0], pos[1], !*noWait, &wantReply
	case "await":
		req.ID = pos[0]
	case "reply":
		req.ID, text = *id, pos[0]
	case "name":
		req.Name = pos[0]
	}

	req.Caller = agentCaller(*hint)
	if req.Caller.SpawnToken == "" && req.Caller.SessionID == "" && req.Caller.AgentPID == 0 {
		return fail(4, "no_session", "could not resolve the calling agent session")
	}
	if text == "-" {
		body, err := io.ReadAll(stdin)
		if err != nil {
			return fail(1, "stdin", err.Error())
		}
		text = string(body)
	}
	if cmd == "send" {
		req.Prompt = text
	} else if cmd == "reply" {
		req.Text = text
	}

	resp, err := call(req, timeout)
	if err != nil {
		return fail(1, "daemon_error", err.Error())
	}
	if !resp.OK {
		if resp.Code == "no_session" {
			return fail(4, resp.Code, resp.Error)
		}
		return fail(1, resp.Code, resp.Error)
	}
	exit := 0
	if msg := resp.Message; msg != nil {
		switch {
		case msg.Failure != nil:
			return fail(1, msg.Failure.Reason, orStr(msg.Failure.Detail, msg.Failure.Reason))
		case msg.Status == protocol.StExpired:
			return fail(1, protocol.StExpired, "message expired")
		case msg.Status == protocol.StFailed:
			return fail(1, protocol.StFailed, "message failed")
		case !msg.Done:
			exit = 3
		}
	}
	_ = out.Encode(mcp.ToolResult(req.Op, resp))
	return exit
}

func agentCaller(hint string) sockapi.Caller {
	c := sockapi.Caller{
		Strict: true, SessionID: orStr(os.Getenv("INTERCOM_SESSION_ID"), os.Getenv("CLAUDE_CODE_SESSION_ID")),
		SpawnToken: os.Getenv("INTERCOM_SPAWN"), Run: os.Getenv("INTERCOM_RUN"),
	}
	if c.SessionID == "" {
		pid, _ := strconv.Atoi(os.Getenv("INTERCOM_AGENT_PID"))
		if pid <= 0 {
			pid = procs.FindNamedAgent(hint)
		}
		c.AgentPID = pid
	}
	return c
}

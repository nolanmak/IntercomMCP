package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/procs"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

func askCaller() sockapi.Caller {
	c := callerFromEnv()
	c.SpawnToken = os.Getenv("INTERCOM_SPAWN")
	c.AgentPID = procs.CallingAgentPID()
	return c
}

func cmdAsk(args []string) int {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fresh := fs.Bool("new", false, "start a new conversation")
	timeout := fs.Duration("timeout", 10*time.Minute, "how long to wait for a reply")
	asJSON := fs.Bool("json", false, "print JSON")
	target := first(args)
	if len(args) != 0 && fs.Parse(args[1:]) != nil {
		return 2
	}
	if target == "" || fs.NArg() != 1 || *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "usage: intercom ask <target> [--new] [--timeout DUR] [--json] <prompt|->")
		return 2
	}
	prompt := fs.Arg(0)
	if prompt == "-" {
		b, err := io.ReadAll(io.LimitReader(os.Stdin, protocol.MaxBody+1))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		prompt = string(b)
	}
	req := sockapi.Request{Op: sockapi.OpAsk, Caller: askCaller(), To: target, Prompt: prompt, New: *fresh}
	if req.Caller == (sockapi.Caller{}) {
		var err error
		req.Cwd, err = os.Getwd()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return runAsk(req, *timeout, *asJSON)
}

func cmdSwitch(args []string) int {
	req := sockapi.Request{Op: sockapi.OpSwitch, Caller: askCaller(), To: first(args)}
	if req.Caller == (sockapi.Caller{}) {
		fmt.Fprintln(os.Stderr, "no registered calling session")
		return 4
	}
	if len(args) > 1 {
		req.Prompt = strings.Join(args[1:], " ")
		return runAsk(req, 10*time.Minute, false)
	}
	resp, err := sockapi.Call(req, 15*time.Second)
	if err != nil || !resp.OK {
		msg, code := sockapi.AskOutput("switch", resp, err)
		fmt.Fprintln(os.Stderr, msg)
		return code
	}
	if resp.SwitchTo == "" {
		fmt.Println("Switch is off.")
	} else {
		fmt.Printf("Talking to %s. Use /switch back to return.\n", resp.SwitchTo)
	}
	return 0
}

func cmdAwait(args []string) int {
	fs := flag.NewFlagSet("await", flag.ContinueOnError)
	timeout := fs.Duration("timeout", 10*time.Minute, "how long to wait for a reply")
	if fs.Parse(reorder(args, nil)) != nil {
		return 2
	}
	if fs.NArg() != 1 || *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "usage: intercom await <id> [--timeout DUR]")
		return 2
	}
	return runAsk(sockapi.Request{Op: sockapi.OpAwait, Caller: askCaller(), ID: fs.Arg(0)}, *timeout, false)
}

func runAsk(req sockapi.Request, timeout time.Duration, asJSON bool) int {
	// Queue once, then wait in bounded intervals for user-specified timeouts.
	// A timeout never enqueues another prompt.
	target := orStr(req.To, "message "+req.ID)
	deadline := time.Now().Add(timeout)
	lookup := req
	if req.Op == sockapi.OpAwait {
		lookup.Op = sockapi.OpStatus
	} else if req.Op == sockapi.OpSwitch {
		req.Wait = true // distinguishes an empty one-shot prompt from a setting
		req.WaitS = waitSeconds(timeout)
		lookup = req
	}
	resp, err := sockapi.Call(lookup, 15*time.Second+time.Duration(lookup.WaitS)*time.Second)
	if err == nil && resp.OK && resp.NoMemory {
		fmt.Fprintln(os.Stderr, "(no memory: resume_dormant is off)")
	}
	for err == nil && resp.OK && !resp.Message.Done && time.Until(deadline) > 0 {
		ws := waitSeconds(time.Until(deadline))
		resp, err = sockapi.Call(sockapi.Request{Op: sockapi.OpAwait, Caller: req.Caller, ID: resp.Message.ID, WaitS: ws}, time.Duration(ws+10)*time.Second)
	}
	result, code := sockapi.AskOutput(target, resp, err)
	if code == 0 {
		if asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{
				"target": req.To, "reply": result, "id": resp.Message.ID, "session": resp.Message.SessionID,
			})
		} else {
			fmt.Println(result)
		}
	} else {
		fmt.Fprintln(os.Stderr, result)
	}
	return code
}

func waitSeconds(timeout time.Duration) int {
	return int((min(timeout, 600*time.Second)-1)/time.Second) + 1
}

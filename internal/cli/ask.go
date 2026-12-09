package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/procs"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

const autoReplyPrefix = "[auto-reply: final message of the turn]\n"

// cleanReply drops the auto-reply marker line (§8.5 output).
func cleanReply(s string) string { return strings.TrimSpace(strings.TrimPrefix(s, autoReplyPrefix)) }

// askCaller resolves who is asking: env ids, a visible spawn token, or the
// agent process above this shell; none of those means the plain terminal.
func askCaller() sockapi.Caller {
	c := callerFromEnv()
	c.SpawnToken = os.Getenv("INTERCOM_SPAWN")
	if c.SessionID == "" && c.SpawnToken == "" {
		c.AgentPID = procs.FindAgent()
	}
	return c
}

func ttyName() string {
	cmd := exec.Command("tty")
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "/dev/")
}

// cmdAsk runs `intercom ask <target> [--new] [--timeout DUR] [--json] <prompt|->`.
func cmdAsk(args []string) int {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fresh := fs.Bool("new", false, "start a new conversation with this target")
	timeout := fs.Duration("timeout", 10*time.Minute, "how long to wait for the answer")
	asJSON := fs.Bool("json", false, "print {target, reply, id, session}")
	if fs.Parse(reorder(args, map[string]bool{"new": true, "json": true})) != nil || fs.NArg() < 2 {
		fmt.Fprintln(os.Stderr, "usage: intercom ask <claude|codex|google|glm> [--new] [--timeout 10m] [--json] <prompt|->")
		return 2
	}
	target, prompt := strings.ToLower(fs.Arg(0)), strings.Join(fs.Args()[1:], " ")
	if prompt == "-" {
		b, _ := io.ReadAll(os.Stdin)
		prompt = string(b)
	}
	cwd, _ := os.Getwd()
	req := sockapi.Request{Op: sockapi.OpAsk, Caller: askCaller(), Target: target, Prompt: prompt, New: *fresh, Cwd: cwd, Name: ttyName(), WaitS: 50}
	resp, err := sockapi.Call(req, 90*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(os.Stderr, "%s failed: %s\n", target, resp.Error)
		switch resp.Code {
		case "bad_target":
			return 2
		case "no_session":
			return 4
		}
		return 1
	}
	if resp.Info != nil && resp.Info["no_memory"] == true {
		fmt.Fprintln(os.Stderr, "(no memory: resume_dormant is off)")
	}
	return finishWait(target, resp.Message, *timeout, *asJSON)
}

// askPrefixed is a one-off /switch message: like ask, with the answer labelled.
func askPrefixed(args []string) int {
	labelReplies = true
	return cmdAsk(args)
}

// labelReplies prefixes printed answers with "<target>: " (one-off /switch).
var labelReplies bool

// finishWait waits for a message's reply and prints it (ask and await).
func finishWait(target string, v *sockapi.MessageView, timeout time.Duration, asJSON bool) int {
	deadline := time.Now().Add(timeout)
	for !v.Done && time.Now().Before(deadline) {
		left := int(time.Until(deadline).Seconds())
		if left > 50 {
			left = 50
		}
		if left < 1 {
			left = 1
		}
		r, err := sockapi.Call(sockapi.Request{Op: sockapi.OpAwait, ID: v.ID, WaitS: left}, time.Duration(left+10)*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if !r.OK {
			fmt.Fprintf(os.Stderr, "%s failed: %s\n", target, r.Error)
			return 1
		}
		v = r.Message
	}
	switch {
	case !v.Done:
		fmt.Fprintf(os.Stderr, "%s is still working (id %s); run intercom await %s\n", target, v.ID, v.ID)
		return 3
	case v.Status == protocol.StReplied:
		if asJSON {
			b, _ := json.Marshal(map[string]string{"target": target, "reply": cleanReply(v.Reply), "id": v.ID, "session": v.SpawnedAddress})
			fmt.Println(string(b))
		} else if labelReplies {
			fmt.Printf("%s: %s\n", target, cleanReply(v.Reply))
		} else {
			fmt.Println(cleanReply(v.Reply))
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "%s failed: %s\n", target, failStr(v.Failure))
		return 1
	}
}

// cmdAwait runs `intercom await <id> [--timeout DUR] [--json]`.
func cmdAwait(args []string) int {
	fs := flag.NewFlagSet("await", flag.ContinueOnError)
	timeout := fs.Duration("timeout", 10*time.Minute, "how long to wait")
	asJSON := fs.Bool("json", false, "print JSON")
	if fs.Parse(reorder(args, map[string]bool{"json": true})) != nil || fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: intercom await <id> [--timeout 10m] [--json]")
		return 2
	}
	r, err := sockapi.Call(sockapi.Request{Op: sockapi.OpStatus, ID: fs.Arg(0)}, 15*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !r.OK {
		fmt.Fprintln(os.Stderr, "error:", r.Error)
		return 1
	}
	return finishWait("reply", r.Message, *timeout, *asJSON)
}

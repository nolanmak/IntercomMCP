// Package cli implements the intercom command line (spec §8.3).
package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/daemon"
	"github.com/nolanmak/IntercomMCP/internal/hooks"
	"github.com/nolanmak/IntercomMCP/internal/mcp"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/setup"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
)

// Version is set at build time.
var Version = "dev"

// Hooks registered by later stages (login, setup, doctor, transport).
var (
	LoginFunc      func(args []string) int
	LogoutFunc     func(args []string) int
	SetupFunc      func(args []string) int
	DoctorFunc     func(args []string) int
	StartTransport func(d *daemon.Daemon)
)

const usage = `intercom — let Claude Code and Codex sessions message each other

Usage:
  intercom agent <sessions|send|await|reply|inbox|name|whoami> [--agent claude|codex]
  intercom sessions [--machine M] [--json]   list sessions you can message
  intercom send <to> <prompt|-> [--wait] [--timeout 30m] [--no-reply] [--ttl 24h]
               [--spawn-agent claude|codex|gemini|opencode --spawn-cwd DIR [--visible] [--spawn-model glm]]
  intercom ask <claude|codex|google|glm> [--new] <prompt|->
                                              ask another agent; prints its answer (one conversation per target)
  intercom switch [claude|codex|google|glm|back] [prompt…]
                                              in an agent session: send what you type to another agent
  intercom status <id>                        message status and reply
  intercom await <id> [--timeout 10m]         wait for a reply and print it
  intercom inbox [<session>]                  messages waiting for a session
  intercom name <new>                         rename the current session
  intercom forget <session>                   remove a session on this device
  intercom whoami
  intercom watch [--session REF] [--thread ID] [--no-backfill] [--json] [--full]
                                              live view of this device's agents
  intercom attach <session>                   open a session's tmux pane (visible spawns)
  intercom login [--hub URL] [--machine NAME] | logout | devices | revoke <machine>
  intercom interface [cli|mcp [claude|codex …]]
  intercom setup [--interface cli|mcp] [--dry-run] [--local] [--no-auto-update] | doctor
  intercom daemon                             run the daemon (normally via launchd/systemd)
  intercom launch opencode [args]             run OpenCode so intercom can reach it (setup installs ic-opencode)
  intercom mcp [--agent claude|codex|gemini|opencode]  stdio MCP server (registered by setup)
  intercom hook <claude|codex> <event>        agent hook handler (registered by setup)
  intercom update [--check]                   install the latest release (setup runs this every 10 min)
  intercom auto-update [on|off|status]        toggle automatic updates (on by default)
  intercom version
`

// Main runs the CLI and returns the exit code.
func Main(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Print(usage)
		return 0
	case "version", "--version":
		fmt.Println("intercom", Version)
		return 0
	case "daemon":
		return runDaemon()
	case "mcp":
		fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
		agent := fs.String("agent", "", "claude or codex")
		_ = fs.Parse(rest)
		mcp.Version = Version
		if err := mcp.Run(*agent, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "hook":
		if len(rest) < 2 {
			return 0
		}
		return hooks.Run(rest[0], rest[1], os.Stdin, os.Stdout)
	case "agent":
		return runAgent(rest, os.Stdin, os.Stdout, sockapi.Call)
	case "sessions":
		return cmdSessions(rest)
	case "watch":
		return cmdWatch(rest)
	case "attach":
		return cmdAttach(rest)
	case "update":
		return cmdUpdate(rest)
	case "ask":
		return cmdAsk(rest)
	case "switch":
		return cmdSwitch(rest)
	case "await":
		return cmdAwait(rest)
	case "auto-update":
		return cmdAutoUpdate(rest)
	case "send":
		return cmdSend(rest)
	case "status":
		return cmdStatus(rest)
	case "inbox":
		return cmdInbox(rest)
	case "name":
		return simple(sockapi.Request{Op: sockapi.OpSetName, Name: first(rest)}, func(r *sockapi.Response) { fmt.Println(r.Address) })
	case "forget":
		return simple(sockapi.Request{Op: sockapi.OpForget, Name: first(rest)}, func(*sockapi.Response) {})
	case "whoami":
		return simple(sockapi.Request{Op: sockapi.OpWhoami}, func(r *sockapi.Response) {
			fmt.Printf("%s\nhub: %s (%s)\n", r.Address, orStr(r.Hub, "none"), r.HubState)
		})
	case "devices":
		return simple(sockapi.Request{Op: sockapi.OpDevices}, func(r *sockapi.Response) {
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "MACHINE\tONLINE\tDEVICE")
			for _, d := range r.Devices {
				cur := ""
				if d.Current {
					cur = " (this device)"
				}
				fmt.Fprintf(tw, "%s%s\t%v\t%s\n", d.Machine, cur, d.Online, d.DeviceID)
			}
			tw.Flush()
		})
	case "revoke":
		return simple(sockapi.Request{Op: sockapi.OpRevoke, Machine: first(rest)}, func(*sockapi.Response) { fmt.Println("revoked") })
	case "launch":
		return cmdLaunch(rest)
	case "login":
		return call(LoginFunc, rest)
	case "logout":
		return call(LogoutFunc, rest)
	case "interface":
		return setup.Interface(rest)
	case "setup":
		return call(SetupFunc, rest)
	case "doctor":
		return call(DoctorFunc, rest)
	}
	fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
	return 2
}

func call(f func([]string) int, args []string) int {
	if f == nil {
		fmt.Fprintln(os.Stderr, "not available in this build")
		return 2
	}
	return f(args)
}

func first(a []string) string {
	if len(a) == 0 {
		return ""
	}
	return a[0]
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func runDaemon() int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	if err := config.EnsureHome(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)
	d, err := daemon.New(cfg, logger)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if StartTransport != nil {
		StartTransport(d)
	}
	if err := d.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// callerFromEnv lets CLI commands run inside an agent session act as it.
func callerFromEnv() sockapi.Caller {
	c := sockapi.Caller{SessionID: os.Getenv("INTERCOM_SESSION_ID"), Run: os.Getenv("INTERCOM_RUN")}
	if c.SessionID == "" {
		c.SessionID = os.Getenv("CLAUDE_CODE_SESSION_ID")
	}
	if c.SessionID == "" {
		c.SessionID = os.Getenv("CODEX_THREAD_ID") // Codex gives each shell command its thread id
	}
	return c
}

func simple(req sockapi.Request, ok func(*sockapi.Response)) int {
	req.Caller = callerFromEnv()
	resp, err := sockapi.Call(req, 15*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(os.Stderr, "error: %s\n", resp.Error)
		return 1
	}
	ok(resp)
	return 0
}

func cmdSessions(args []string) int {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	machine := fs.String("machine", "", "")
	asJSON := fs.Bool("json", false, "")
	if fs.Parse(args) != nil {
		return 2
	}
	return simple(sockapi.Request{Op: sockapi.OpSessions, Machine: *machine}, func(r *sockapi.Response) {
		if *asJSON {
			b, _ := json.MarshalIndent(r.Sessions, "", "  ")
			fmt.Println(string(b))
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "ADDRESS\tAGENT\tSTATE\tADAPTERS\tCWD")
		for _, s := range r.Sessions {
			fmt.Fprintf(tw, "%s/%s\t%s\t%s\t%s\t%s\n", s.Machine, s.Name, s.Agent, s.State, strings.Join(s.Adapters, ","), s.Cwd)
		}
		tw.Flush()
		if r.HubState != "" {
			fmt.Fprintln(os.Stderr, "hub:", r.HubState)
		}
	})
}

// reorder moves flags after positional args to the front so `send to msg --wait` works.
func reorder(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			name := strings.TrimLeft(strings.SplitN(a, "=", 2)[0], "-")
			if !strings.Contains(a, "=") && !boolFlags[name] && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func cmdSend(args []string) int {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	wait := fs.Bool("wait", false, "")
	timeout := fs.Duration("timeout", 30*time.Minute, "")
	noReply := fs.Bool("no-reply", false, "")
	ttl := fs.Duration("ttl", 24*time.Hour, "")
	spawnAgent := fs.String("spawn-agent", "", "")
	spawnCwd := fs.String("spawn-cwd", "", "")
	visible := fs.Bool("visible", false, "")
	model := fs.String("spawn-model", "", "")
	if fs.Parse(reorder(args, map[string]bool{"wait": true, "no-reply": true, "visible": true})) != nil {
		return 2
	}
	if (*spawnAgent == "") != (*spawnCwd == "") || ((*visible || *model != "") && *spawnAgent == "") {
		fmt.Fprintln(os.Stderr, "--spawn-agent and --spawn-cwd go together; --visible and --spawn-model need both")
		return 2
	}
	if fs.NArg() < 2 && !(fs.NArg() == 1 && *spawnAgent != "") {
		fmt.Fprintln(os.Stderr, "usage: intercom send <to> <prompt|-> [--wait]")
		return 2
	}
	to, prompt := fs.Arg(0), fs.Arg(1)
	if *spawnAgent != "" && fs.NArg() == 1 {
		to, prompt = "", fs.Arg(0)
	}
	if prompt == "-" {
		b, _ := io.ReadAll(os.Stdin)
		prompt = string(b)
	}
	want := !*noReply
	req := sockapi.Request{Op: sockapi.OpSend, Caller: callerFromEnv(), To: to, Prompt: prompt, WantReply: &want, TTLS: int(ttl.Seconds())}
	if *spawnAgent != "" {
		req.Spawn = &protocol.Spawn{Agent: *spawnAgent, Cwd: *spawnCwd, Visible: *visible, Model: *model}
	}
	resp, err := sockapi.Call(req, 30*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintf(os.Stderr, "error: %s\n", resp.Error)
		return 1
	}
	id := resp.Message.ID
	if !*wait {
		fmt.Println(id)
		if resp.Message.Status == protocol.StFailed {
			fmt.Fprintln(os.Stderr, "failed:", failStr(resp.Message.Failure))
			return 1
		}
		return 0
	}
	deadline := time.Now().Add(*timeout)
	v := resp.Message
	for !v.Done {
		left := time.Until(deadline)
		if left <= 0 {
			fmt.Println(id)
			fmt.Fprintln(os.Stderr, "timed out; message continues:", v.Status)
			return 3
		}
		ws := int(left.Seconds())
		if ws > 600 {
			ws = 600
		}
		if ws < 1 {
			ws = 1
		}
		r, err := sockapi.Call(sockapi.Request{Op: sockapi.OpAwait, ID: id, WaitS: ws}, time.Duration(ws+20)*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if !r.OK {
			fmt.Fprintln(os.Stderr, "error:", r.Error)
			return 1
		}
		v = r.Message
	}
	return printResult(v)
}

func failStr(f *protocol.Failure) string {
	if f == nil {
		return "unknown"
	}
	if f.Detail != "" {
		return f.Reason + " (" + f.Detail + ")"
	}
	return f.Reason
}

func printResult(v *sockapi.MessageView) int {
	switch v.Status {
	case protocol.StReplied:
		fmt.Println(v.Reply)
		return 0
	case protocol.StDelivered:
		fmt.Println("delivered")
		return 0
	case protocol.StFailed:
		fmt.Fprintln(os.Stderr, "failed:", failStr(v.Failure))
		return 1
	case protocol.StExpired:
		fmt.Fprintln(os.Stderr, "expired")
		return 1
	}
	fmt.Println(v.Status)
	return 0
}

func cmdStatus(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: intercom status <id>")
		return 2
	}
	resp, err := sockapi.Call(sockapi.Request{Op: sockapi.OpStatus, ID: args[0]}, 10*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !resp.OK {
		fmt.Fprintln(os.Stderr, "error:", resp.Error)
		return 1
	}
	v := resp.Message
	fmt.Printf("id:      %s\nto:      %s\nstatus:  %s\n", v.ID, v.To, v.Status)
	if v.SpawnedAddress != "" {
		fmt.Printf("spawned: %s\n", v.SpawnedAddress)
	}
	if v.Failure != nil {
		fmt.Printf("failure: %s\n", failStr(v.Failure))
	}
	if v.Reply != "" {
		fmt.Printf("reply:\n%s\n", v.Reply)
	}
	return 0
}

func cmdInbox(args []string) int {
	return simple(sockapi.Request{Op: sockapi.OpPeekInbox, Name: first(args)}, func(r *sockapi.Response) {
		if len(r.Inbox) == 0 {
			fmt.Println("(empty)")
		}
		for _, m := range r.Inbox {
			fmt.Printf("%s  from %s  (%s, %s)\n%s\n\n", m.ID, m.From, m.Kind, m.CreatedAt, m.Body)
		}
	})
}

var _ = errors.New

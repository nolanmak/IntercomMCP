package cli

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/update"
)

// skipScheduled: the scheduled job (`update --quiet`) does nothing when the
// user turned auto-update off. A manual `intercom update` always runs.
func skipScheduled() bool {
	c, err := config.Load()
	return err == nil && !c.AutoUpdateEnabled()
}

// cmdAutoUpdate runs `intercom auto-update [on|off|status]`.
func cmdAutoUpdate(args []string) int {
	c, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "auto-update:", err)
		return 1
	}
	arg := "status"
	if len(args) > 0 {
		arg = args[0]
	}
	switch arg {
	case "on", "off":
		c.SetAutoUpdate(arg == "on")
		if err := c.Save(); err != nil {
			fmt.Fprintln(os.Stderr, "auto-update:", err)
			return 1
		}
	case "status":
	default:
		fmt.Fprintln(os.Stderr, "usage: intercom auto-update [on|off|status]")
		return 2
	}
	state := "on"
	if !c.AutoUpdateEnabled() {
		state = "off"
	}
	fmt.Printf("auto-update is %s (checks GitHub releases every 10 minutes; `intercom update` works either way)\n", state)
	return 0
}

// cmdUpdate runs `intercom update [--check] [--quiet]`: install the latest
// GitHub release if it is newer, then restart the daemon.
func cmdUpdate(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "only report whether an update is available")
	quiet := fs.Bool("quiet", false, "print only when something changes")
	if fs.Parse(args) != nil {
		return 2
	}
	if *quiet && !*check && skipScheduled() {
		return 0
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "update:", err)
		return 1
	}
	u := &update.Updater{API: "https://api.github.com", Repo: "nolanmak/IntercomMCP", Current: Version, Exe: exe}
	res, err := u.Run(*check)
	if err != nil {
		fmt.Fprintln(os.Stderr, "update:", err)
		return 1
	}
	switch {
	case res.Updated:
		fmt.Printf("updated intercom %s -> %s (%s)\n", Version, res.Latest, exe)
		refreshSetup(exe)
		restartDaemon()
	case res.Available:
		fmt.Printf("update available: %s -> %s\n", Version, res.Latest)
	case !*quiet:
		fmt.Printf("intercom %s is up to date (latest %s)\n", Version, res.Latest)
	}
	return 0
}

// postUpdateSetupArgs re-runs setup with the new binary. --local skips sign-in
// (a signed-in machine stays signed in); every step is idempotent.
func postUpdateSetupArgs() []string { return []string{"setup", "--local"} }

func refreshSetup(exe string) {
	out, err := exec.Command(exe, postUpdateSetupArgs()...).CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "update: setup refresh: %v\n", err)
	}
	fmt.Print(string(out))
}

func restartDaemon() {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("launchctl", "kickstart", "-k", fmt.Sprintf("gui/%d/ai.intercom.daemon", os.Getuid()))
	case "linux":
		cmd = exec.Command("systemctl", "--user", "restart", "intercom.service")
	default:
		return
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "update: restart daemon: %v: %s\n", err, out)
	}
}

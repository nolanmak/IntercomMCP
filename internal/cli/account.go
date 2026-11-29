package cli

import (
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/nolanmak/IntercomMCP/internal/config"
	"github.com/nolanmak/IntercomMCP/internal/daemon"
	"github.com/nolanmak/IntercomMCP/internal/protocol"
	"github.com/nolanmak/IntercomMCP/internal/setup"
	"github.com/nolanmak/IntercomMCP/internal/sockapi"
	"github.com/nolanmak/IntercomMCP/internal/transport"
)

func init() {
	LoginFunc = cmdLogin
	LogoutFunc = cmdLogout
	StartTransport = startTransport
	SetupFunc = func(a []string) int { return setup.Setup(a, cmdLogin) }
	DoctorFunc = setup.Doctor
}

// startTransport connects the daemon to its hub if the device is signed in,
// and again whenever the config is reloaded after `intercom login`.
func startTransport(d *daemon.Daemon) {
	d.TransportFactory = func(cfg *config.Config) daemon.Transport {
		tok := config.ReadToken()
		if !cfg.SignedIn() || tok == "" || cfg.HubURL == "" {
			return nil
		}
		return transport.Start(d, cfg.HubURL, tok, Version, log.New(os.Stderr, "", log.LstdFlags))
	}
	d.RestartTransport()
}

func cmdLogin(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	hub := fs.String("hub", "", "hub URL (default: the official hub, or the current one)")
	machine := fs.String("machine", "", "this device's name in addresses")
	ghToken := fs.String("github-token", os.Getenv("INTERCOM_GITHUB_TOKEN"), "use this GitHub token instead of the device flow")
	if fs.Parse(args) != nil {
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	hubURL := *hub
	if hubURL == "" {
		hubURL = cfg.HubURL
	}
	if hubURL == "" {
		hubURL = config.DefaultHubURL
	}
	if hubURL != cfg.HubURL {
		// A token is bound to its hub: never send it to a different one (§6.1).
		_ = config.DeleteToken()
		cfg.DeviceID = ""
	}
	m := *machine
	if m == "" {
		m = cfg.Machine
	}
	if !protocol.ValidName(m) {
		fmt.Fprintln(os.Stderr, "machine name must be lowercase letters, digits and dashes")
		return 2
	}
	var ac transport.AuthConfig
	if err := transport.HTTP(hubURL, "", "GET", "/v1/auth/config", nil, &ac); err != nil {
		fmt.Fprintf(os.Stderr, "cannot reach hub %s: %v\n", hubURL, err)
		return 1
	}
	gh := *ghToken
	if gh == "" {
		if ac.GitHubClientID == "" {
			fmt.Fprintln(os.Stderr, "this hub has no GitHub client id configured")
			return 1
		}
		gh, err = transport.GitHubDeviceFlow(ac.GitHubClientID, func(code, uri string) {
			fmt.Printf("To sign in, open %s and enter the code %s\n", uri, code)
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	var ex transport.Exchange
	err = transport.HTTP(hubURL, "", "POST", "/v1/auth/exchange", map[string]string{
		"github_token": gh, "machine": m, "device_id": cfg.DeviceID,
	}, &ex)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sign-in failed:", err)
		return 1
	}
	cfg.HubURL, cfg.Machine, cfg.DeviceID, cfg.UserID, cfg.Login = hubURL, ex.Machine, ex.DeviceID, ex.UserID, ex.Login
	if err := cfg.Save(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := config.WriteToken(ex.Token); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("Signed in as %s on %s; this device is %s.\n", ex.Login, hubURL, ex.Machine)
	if _, err := sockapi.Call(sockapi.Request{Op: sockapi.OpReload}, 5*time.Second); err != nil {
		fmt.Println("Start the daemon (`intercom daemon` or `intercom setup`) to connect.")
	}
	return 0
}

func cmdLogout(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if tok := config.ReadToken(); tok != "" && cfg.HubURL != "" {
		if err := transport.HTTP(cfg.HubURL, tok, "DELETE", "/v1/devices/"+cfg.Machine, nil, nil); err != nil {
			fmt.Fprintln(os.Stderr, "warning: could not revoke on the hub:", err)
		}
	}
	_ = config.DeleteToken()
	cfg.DeviceID, cfg.UserID, cfg.Login = "", 0, ""
	_ = cfg.Save()
	_, _ = sockapi.Call(sockapi.Request{Op: sockapi.OpReload}, 5*time.Second)
	fmt.Println("Signed out; this device routes locally only.")
	return 0
}

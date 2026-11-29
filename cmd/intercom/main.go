// Command intercom lets Claude Code and Codex sessions message each other.
package main

import (
	"os"

	"github.com/nolanmak/IntercomMCP/internal/cli"
)

var version = "dev"

func main() {
	cli.Version = version
	os.Exit(cli.Main(os.Args[1:]))
}

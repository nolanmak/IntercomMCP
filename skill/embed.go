// Package skill embeds the agent skill installed by `intercom setup`.
package skill

import _ "embed"

// Content is skill/SKILL.md.
//
//go:embed SKILL.md
var Content string

// Marker identifies files intercom manages (setup only overwrites those).
const Marker = "<!-- managed by intercom setup -->"

// CLIContent is the shell-based intercom skill.
//
//go:embed SKILL-cli.md
var CLIContent string

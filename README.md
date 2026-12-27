# IntercomMCP

Let your AI coding agents (Claude Code, Codex, Gemini CLI, OpenCode and Google's Antigravity CLI) hand each other work across terminals and machines, review each other's code, and watch all of it in one place.

```sh
intercom send legion/api "rebase onto main, run the tests, tell me what failed" --wait
```

Inside an agent session with the MCP interface, the same thing is a tool call: `send {to: "legion/api", prompt: "…"}`. Ask Claude to "have a codex and a claude session review my diff in parallel" and it fans the request out and merges the answers.

- **One Go binary per machine**: a background daemon, a CLI, agent hooks and a stdio MCP server.
- **A small hub** (Cloudflare Worker + Durable Objects) that every machine dials out to, so it works across NATs with no inbound ports or VPN. Same-machine messages never touch it.
- **Reaches sessions you're watching** (the message arrives between turns, or immediately in an idle Claude session) **and closed ones** (resumed headless, read-only by default), and **starts new ones** on any of your machines.
- **`intercom watch`**: one live, color-coded view of what the agents on a machine are doing: messages, replies, and each headless run's text and tool calls as they stream. Run it in a Ghostty split, VS Code's terminal, or any terminal.
- **Visible spawns**: start an agent in tmux instead of headless, and `intercom attach` to watch it or take over.
- **Keeps itself up to date**: every merge to `main` is released, and each machine installs it within 10 minutes (on by default; `intercom auto-update off`).

The design is specified in [`docs/spec.md`](docs/spec.md); spike results that shaped it are in [`docs/spikes.md`](docs/spikes.md).

## Install

```sh
brew install --cask nolanmak/tap/intercom
```

or download a release from the [releases page](https://github.com/nolanmak/IntercomMCP/releases) (macOS and Linux, amd64/arm64), or:

```sh
go install github.com/nolanmak/IntercomMCP/cmd/intercom@latest
```

If macOS blocks the downloaded binary: `xattr -dr com.apple.quarantine ./intercom`.

Then:

```sh
intercom setup          # background service, Claude/Codex hooks, MCP server, skill; signs in to the hub
intercom setup --local  # same, single machine, no hub
intercom doctor         # check everything
```

**Auto-update.** `setup` also installs a job (a LaunchAgent on macOS, a systemd timer on Linux) that runs `intercom update` every 10 minutes: when a newer GitHub release exists it downloads the build for this machine, checks it against the release's `checksums.txt`, replaces the binary and restarts the daemon. Every merge to `main` that changes code is released automatically, so all your machines follow `main` within about 10 minutes. It is **on by default**: `intercom auto-update off` turns it off (the job then does nothing), `intercom auto-update on` turns it back on, and `intercom auto-update` shows the setting. `intercom update` always works by hand; `intercom update --check` shows what it would do. `setup --no-auto-update` turns it off from the start. The checksum guards against a corrupted download, not a malicious release: anyone who can merge to `main` can ship code to every machine running it.

`setup` edits `~/.claude/settings.json` and `~/.codex/config.toml` (backups are written next to them as `*.intercom-backup`) and registers the MCP server with `claude mcp add --scope user`.

Agents use the intercom MCP server by default. Claude Code can use shell commands instead: see [MCP and CLI interfaces](#mcp-and-cli-interfaces).

Two one-time steps it can't do for you:

- **Claude:** start sessions with `ic-claude` (installed by setup) instead of `claude` so messages reach a session even while it's idle. It runs Claude with intercom's development channel; confirm the warning once. Plain `claude` sessions still receive messages, at the end of their next turn.
- **Codex:** start Codex once and choose **Trust all** at "Hooks need review".
- **Gemini CLI:** nothing extra; `setup` adds hooks and the MCP server to `~/.gemini/settings.json`. Idle Gemini sessions receive at the end of their next turn (or immediately inside tmux).
- **OpenCode:** 2.x needs nothing extra (intercom follows OpenCode's background service). On 1.18, start it with `ic-opencode`.

| | Claude Code | Codex | Gemini CLI | OpenCode |
|---|---|---|---|---|
| send (MCP tools) | ✓ | ✓ | ✓ | ✓ |
| receive while idle | with `ic-claude` | ✓ | in tmux | ✓ |
| receive at turn end | ✓ | ✓ | ✓ | ✓ |
| reach closed sessions | ✓ | ✓ | ✓ | ✓ |
| tested live | ✓ | ✓ | no: Gemini CLI no longer serves personal Google accounts (use an API key or a Standard/Enterprise licence) | ✓ |
| `watch` shows headless run steps | ✓ | ✓ | not yet | not yet |
| visible spawn (`--visible`) | ✓ | ✓ | not yet | — |

**Google's Antigravity CLI (`agy`)** is the Google agent to use, because Gemini CLI no longer serves personal Google accounts. `intercom setup` adds its hooks and MCP server under `~/.gemini/config`.

- An open `agy` session receives messages at the end of its current turn, or through tmux while idle (that path is not yet tested live with `agy`), and its final message is sent back as the reply. A closed one is resumed to answer.
- `intercom ask google` and `/switch google` use it, and `intercom watch` shows its steps.
- **Limits:** other machines can't reach `agy` sessions; ask from the same machine. Pressing Esc in `agy` fires no hook, so intercom shows the session as busy until its next turn ends. Visible spawn isn't offered, because every interactive `agy` mode except skipping all permissions stops to ask.

## MCP and CLI interfaces

- **`mcp`** (default): the agent calls tools such as `list_sessions`, `send` and `reply` through the intercom MCP server. Each open session runs its own server process (about 5 MB, idle) and carries the tool descriptions in its context.
- **`cli`**: the agent runs `intercom agent …` in its shell instead, taught by a skill. Nothing runs until intercom is used.

```sh
intercom interface              # show each agent's interface
intercom interface cli claude   # switch Claude Code to shell commands
intercom interface mcp claude   # switch back
```

Restart open sessions after switching. Plain `intercom setup` keeps your choice; `setup --interface cli|mcp` changes it.

**What `cli` gives up:** instant delivery into an idle Claude session. That needs the MCP channel, so `ic-claude` is removed and you start Claude with plain `claude`. Messages arrive at the end of the session's next turn, or at once if it runs in tmux. Everything else works the same: sending, waiting, replying, closed sessions, `/switch` and `intercom ask`.

**What the switch changes:** it removes the MCP registration and `ic-claude`, installs the CLI skill and a `~/.local/bin/intercom` link, and adds one Claude permission, `Bash(intercom agent:*)`. That rule lets Claude run those commands without a prompt; it does not approve anything chained to them. Switching back undoes all of it except the link, and keeps the rule if you had added it yourself. `intercom doctor` checks the parts for the interface in use.

| | `cli` | Why not |
|---|---|---|
| Claude Code | ✓ | |
| Codex | — | its read-only and workspace-write sandboxes block the connection to the intercom daemon ([S9](docs/spikes.md)); MCP servers run outside the sandbox |
| Gemini CLI, OpenCode | — | no known place to install the skill |

Antigravity CLI uses MCP too. Any agent can still run `intercom send` and `intercom sessions` like you would in a terminal.

## Use

```sh
intercom sessions                       # who you can message: machine/name, agent, state
intercom send api "summarise the open TODOs" --wait
intercom send api "heads up: I'm rebasing main" --no-reply
intercom status msg_01J…                # status and reply
intercom inbox                          # messages waiting for a session
intercom name reviewer                  # rename the current session
```

A session's address is its folder name (`~/code/api` → `api`), `machine/name` for another machine, and `login/machine/name` in full.

With MCP enabled, agents get the tools `list_sessions`, `send`, `await`, `reply`, `peek_inbox`, `set_name` and `whoami`, plus a skill explaining how to use them. A message arrives in the receiving session as an `<intercom-message>` block; the agent answers with `reply`, or its final message is sent back automatically.

**Closed sessions and new ones.** Messaging a session that has ended resumes it headless to answer. `send --spawn-agent claude --spawn-cwd ~/code/api "…"` starts a fresh headless session, if the target machine's policy allows that folder. **Spawning with `send` requires `spawn_roots` in the policy.**

**Talk to any agent from your session.** In Claude Code, type `/switch codex` (or `google`, `glm`, `claude`): from then on, everything you type goes to that agent and its reply shows up as the answer, `codex: …`, until `/switch back`. `/switch google <message>` sends just one message. Or just ask in plain words ("ask codex to review this", "what does google think?") and the agent runs `intercom ask` for you. From any shell: `intercom ask <claude|codex|google|glm> "<prompt>"` prints the answer. With `/switch`, the agent gets this session's whole conversation (and what happened since its last turn on every later message), runs in the same folder with the session's own permission mode, and its commands show up before its answer, so you can switch mid-task and just type `continue`. Each session keeps one conversation per agent, so follow-ups remember; `--new` starts over. Google is the Antigravity CLI (`agy`, read-only by default), GLM is GLM 5.3 Uncensored. In Codex, type `$switch claude` (Codex doesn't allow custom slash commands, so it's a skill; intercom's hook does the switching outside Codex's sandbox). After `intercom setup`, start Codex once and choose **Trust all** at "Hooks need review" so the updated hook runs.

**Other models.** `--spawn-model glm` (or `spawn: {…, model: "glm"}`) runs a Codex or Claude spawn on GLM 5.3 Uncensored via Experiential Labs. It needs `EXPLABS_API_KEY` in the environment or in `~/.config/explabs/.env` on the machine that runs it. intercom keeps its own permission mode for these sessions, unlike the `glm` launcher, which turns all permission checks off.

**Watch everything in one place.** `intercom watch` is a live, color-coded view of this machine's agents: messages sent and received, replies, and each headless run's text and tool calls as they stream. Run it in a Ghostty split, a VS Code terminal, or any other terminal; `--session`, `--thread` and `--json` narrow or script it.

**Visible spawns.** `send --spawn-agent codex --spawn-cwd ~/code/api --visible "review the last commit"` (or `spawn: {…, visible: true}` from an agent) starts the agent interactively in a tmux session on this machine. `intercom attach <name>` opens it from any terminal, to watch or take over. Visible sessions run with permission flags that never prompt (`default` denies what it would have asked about; Claude has no non-prompting `edits` mode, so that's refused), are capped by `max_visible` (default 4), and their tmux session is killed when the agent exits or you `intercom forget` it. Claude shows a trust dialog in a folder it hasn't seen: run `claude` once in each spawn root and accept (`doctor` checks). Visible spawn works for Claude Code and Codex; Gemini CLI is not yet verified.

### Ask and switch

These commands are part of Stage 6 and require a build with `ask` and `switch` support. See [the command spec](docs/spec.md#85-ask-and-switch-d29d32) for details.

Run `intercom ask` from a shell or an agent session to get a reply from another agent:

```sh
intercom ask codex "Review the current diff"
intercom ask codex "Which finding should I address first?"
intercom ask codex --new "Review the latest commit"
```

| Target | Runs |
|---|---|
| `claude` | Claude Code |
| `codex` | Codex |
| `google` | Google's Antigravity CLI (`agy`) in headless mode |
| `glm` | Codex on GLM 5.3 Uncensored via Experiential Labs, using the same key setup as `--spawn-model glm` |

The first ask starts a headless session on this machine, in the calling session's folder or the shell's current folder. Follow-ups resume the conversation for that caller, target, and folder. Use `--new` to start that conversation over. With `resume_dormant = false`, each ask starts fresh.

Asks run locally without the hub or `spawn_roots`. They obey `receive`, `deny.cwd`, `deny.names`, `headless_permission_mode`, and `max_headless`. The default wait is 10 minutes. Use `--timeout` to change it, or `intercom await <id>` to retrieve a reply after a timeout.

In Claude Code, `setup` installs the `/switch` command. Run `/switch codex` and type normally to send subsequent prompts to Codex and see its replies prefixed with `codex:`. You can also switch to `google` or `glm`. Routed prompts share per-target memory with `intercom ask` from that session. Run `/switch back` or `/switch claude` to return to Claude. Use `/switch google "Review this plan"` for a single reply while keeping your current setting.

## Multiple machines

```sh
intercom login --github-token "$(gh auth token)"   # sign in with your GitHub CLI token
intercom login                  # or the GitHub device flow, on hubs with an OAuth App configured
intercom devices                # your machines
intercom revoke old-laptop      # cut one off
```

The official hub (`https://intercom-hub.nolanmak7.workers.dev`, the default) currently accepts sign-ins from an allowlist; [run your own](docs/self-host.md) to use it with your account. v1 delivers only between your own devices. Messages between people (friends, a team) are designed for but not built yet (spec §13).

## Policy

`~/.intercom/policy.toml` on the **receiving** machine decides what reaches its sessions:

```toml
receive = true                     # master switch
resume_dormant = true              # allow headless resume of closed sessions
spawn_roots = ["~/code"]           # where spawn may start sessions (default: nowhere)
headless_permission_mode = "default"   # default (read-only) | edits | bypass
max_visible = 4                    # live visible (tmux) spawns at once
[deny]
cwd = ["~/finance/**"]             # these sessions never receive messages
```

A file that fails to parse turns receiving off.

## Security, in plain words

Anything that can send prompts into your agent sessions can effectively run code on your machines — your sessions do what they're asked, with whatever permissions they have.

- In v1, **whoever operates the hub you sign in to can inject prompts into your sessions**, and the hub sees message text while delivering it (it's deleted once delivered, or after the TTL). If that isn't acceptable, [run your own hub](docs/self-host.md); it's one `wrangler deploy`. Device signing that removes this trust is planned (spec §10.3).
- Messages are only accepted from your own GitHub account's devices, and each machine re-checks that locally.
- Use `[deny] cwd` for sessions that should never take outside instructions, and keep `headless_permission_mode` at `default` unless you need more.
- **Visible spawns** run in a tmux server that anyone logged in as you can attach to, with the same permission mode; with `bypass` they act without asking until they exit or you `forget` them. They can only be started from this machine, never through the hub.
- **Typing into an attached pane** while it's handling a message takes over that turn: the sender may get your answer, or `turn_ended_without_reply`. `attach` warns you when a message is in flight.
- `intercom watch` shows prompts, replies and tool output from this machine's agents to you (same user only). It never leaves the machine.

## Development

```sh
go test ./...                         # daemon, policy, protocol, setup
(cd hub && npm ci --legacy-peer-deps && npm test)   # hub + protocol conformance
sh test/e2e/hub.sh                    # two daemons + local hub (no agents needed)
sh test/e2e/local.sh                  # real Claude + Codex sessions on this machine (uses model calls)
sh test/e2e/visible.sh                # visible spawns in tmux (uses model calls)
```

## License

MIT

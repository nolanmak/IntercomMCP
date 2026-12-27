# IntercomMCP — Specification

Status: **v0.10** (2026-12-09). v0.9 is implemented; v0.8 (optional MCP) is parked. The v0.10 addition (D33–D35, §8.6, Stage 7) is designed, not built. This document is the source of truth. Coding agents build what is
written here; anything not written here is a question, not a license to guess. Decisions are numbered
(D1…) so code, issues and amendments can cite them.

**Amendment rule.** Later changes (including Stage 0 spike results) edit the affected sections in
place, bump the version line above, and add a line to the changelog at the end. A decision that is
replaced keeps its number and is marked `Superseded by Dn`; numbers are never reused.

## 1. What this is

IntercomMCP lets an AI coding session (Claude Code or Codex) send a prompt into another session and,
optionally, wait for that session's answer. The sessions may be on the same machine or on different
machines; in v2 they may belong to different people.

It is three things:

1. **`intercom`** — one Go binary per machine. It runs as a background **daemon**, as a **CLI**
   (`intercom send …`), as a **hook handler** (`intercom hook …`) and as a stdio **MCP server**
   (`intercom mcp`).
2. **The hub** — a Cloudflare Worker with Durable Objects that every daemon connects to over an
   outbound WebSocket. It authenticates devices and routes messages between machines. No machine
   accepts inbound connections.
3. **The skill** — `skill/SKILL.md`, which teaches agents when and how to use the tools.

### 1.1 Problem

Coordinating several agent sessions today means a human copy-pastes between terminals, or agents poll
shared files. Claude Code has a built-in peer-messaging tool, but it covers only Claude sessions on
its own account plumbing; Codex has nothing equivalent across machines. There is no way for a Codex
session on one machine to hand a task to a Claude session on another and get the result back.

### 1.2 Goals

- G1. A registered session can send a prompt to any session it is allowed to reach, by name.
- G2. The sender can get the receiver's answer back, and can block for it (bounded, §8.4).
- G3. Works across NAT and firewalls with zero inbound ports and no VPN.
- G4. Reaches interactive sessions a human is watching **and** sessions nobody has open (D3).
- G5. The receiving machine always has the final say over what reaches its sessions (D9).
- G6. Open source (MIT); anyone can self-host the hub; Nolan also runs a public instance (D2).

## 2. Decisions

| # | Decision | Why |
|---|---|---|
| D1 | Local binary in **Go**. Hub in **TypeScript** on Cloudflare Workers. | Go: single static binary, cross-compiles for macOS/Linux. Hub language is fixed by the platform. (User decision 2026-11-28.) |
| D2 | **Self-hostable hub + an official hosted instance.** Released binaries default to the official hub URL; `intercom login --hub <url>` overrides. | A shared hub lets people reach each other (v2) and gives single users zero setup; self-hosting keeps it trustworthy. (User decision.) |
| D3 | v1 reaches **live** sessions (interactive, a process is running) and **dormant** sessions (no process; reached by a headless resume run), and can **spawn** new headless sessions. | The human sees messages arrive in sessions they watch; closed sessions can still do work. (User decision: "both".) |
| D4 | The daemon keeps **one outbound WebSocket** to the hub. Messages between sessions on the same device are routed **locally** and never touch the hub. | No inbound ports (G3). Same-device use works offline and keeps those prompts off the hub. |
| D5 | Hub state: **one Durable Object per user** (`UserHub`) declared as a SQLite-backed class (`new_sqlite_classes` in the first migration), using the WebSocket **hibernation API** and **alarms** for expiry. One more DO, `Directory`, maps login → user id. No D1, no KV. | Single-writer consistency per user without a database; hibernation keeps idle connections near-free. SQLite backing can't be switched on later, so it is fixed now. |
| D6 | Identity = **GitHub account**, keyed by numeric GitHub user id. Logins are display and lookup only, never an authorization key. Sign-in uses the **GitHub OAuth device flow** (§10.4). | Device flow suits a CLI. Logins can be renamed; ids can't. |
| D7 | Addresses are `login/machine/session` with relative short forms (§5). | Short to type, unambiguous when qualified. |
| D8 | **Explicit reply first, automatic reply as fallback.** The receiver answers with the `reply` tool; if the turn handling a message ends without one, the daemon sends that turn's final assistant text (§7.5). | Explicit is unambiguous; the fallback makes waiting work when an agent forgets. |
| D9 | **The local daemon has final say.** Every inbound message is checked against the receiving device's policy (§10.2), including the same-user rule, regardless of what the hub decided. | A misconfigured or buggy hub must not be able to reach a session local policy excludes. §10.3 states what this does *not* protect against. |
| D10 | v1 is **single-user**: messages flow only between devices of one GitHub account. The hub rejects cross-user sends, and each receiving daemon independently rejects any envelope whose `from.user_id` is not its own. | Ship the core safely first. v2 is additive (§13). |
| D11 | **Delivery is chosen per message, not per session** (§7.3). Push adapters for live sessions: `claude-channel`, `codex-queue`, `tmux`; turn-end adapter: `stop-hook`; dormant/spawn adapters: `claude-resume`, `codex-resume` (and the Gemini and OpenCode equivalents); visible-spawn adapter: `visible-spawn` (v0.7). | A session's reachability changes over its life (channel subscribed or not, live or dormant); fixing the adapter at registration breaks that. |
| D12 | **Exactly one in-flight message per session.** A message is handed to a live session only when its `in_flight` slot is empty **and** its state is `idle` (the `stop-hook` adapter hands over at the instant the turn ends, §7.3). The slot is set at hand-over and cleared by `TurnEnded` (§7.4) or the watchdog; the state is changed only by real turn events, never by the watchdog. | Two conditions with separate owners: the slot tracks *our* message, the state tracks whether *any* turn is running. Neither can push into a running turn. |
| D13 | The **sending daemon** is the single home of a message's status and its reply (§8.2). The hub's metadata log is for operator debugging only; no client reads it. | Two homes for one fact drift apart. |
| D14 | Hub retention: the body is stored until the recipient device acks it (after the recipient's durable commit) or it expires; then deleted. Metadata without body (ids, from, to, status, timestamps) is kept 7 days, purged by alarm. | Minimise what the hub holds while guaranteeing at-least-once delivery. |
| D15 | Bodies are plain UTF-8 text, max **32 KiB** (bytes, body only, wrapper excluded). Prompts over the limit are rejected (`too_large`); replies over the limit are truncated by the replying daemon with a marker (§7.5). | Delegation prompts fit; losing a finished turn's work to a size error is worse than truncation. |
| D16 | Wire protocol: versioned JSON frames defined in `protocol/schema.json`. TS types are generated from the schema; Go types are hand-written. Fixtures in `protocol/fixtures/{valid,invalid,extra-fields}/`: both test suites must parse every valid fixture and re-serialise it to a JSON value **semantically equal** to the input (key order and absent-vs-null for optional fields ignored); reject every invalid fixture; and parse every extra-fields fixture successfully (unknown fields ignored, not round-tripped). Runs in CI. | Generation keeps TS exact; fixtures make Go drift fail the build. |
| D17 | All local files live in **`~/.intercom/`** (mode 0700) on both macOS and Linux: `config.toml`, `policy.toml`, `token`, `state.db`, `daemon.sock`, `logs/`. The device token is a 0600 file, not a keychain item. | One path avoids `$XDG_RUNTIME_DIR` being unset under SSH/cron. Keychain ACLs prompt again after every binary upgrade and a LaunchAgent can't answer the prompt. |
| D18 | Delivery is **at-least-once with dedup by message id** at every hop (hub, receiving daemon). | Reconnects and lost acks cause redelivery; dedup turns that into exactly-once processing. |
| D19 | **Watch events are display-only.** The daemon keeps a bounded, memory-only **ring** of watch events (§7.12) and streams it to `watch` connections. No code reads the ring to make a decision. Message status stays in `state.db` (D13). | The human wants to watch the agents work in one place, like a shared thread. If code read the ring, it would be a second home for status (D13). Memory-only keeps tool output off disk. |
| D20 | **Headless runs use each agent's streaming output**: Claude `--output-format stream-json --verbose` and Gemini `-o stream-json` (Codex `exec --json` and OpenCode `--format json` already stream). One line reader per run feeds three consumers: the id extractor (re-keying, as today), the reply extractor (per agent, §7.9; Codex still reads its `-o` file), and the watch normalizer (§7.12). Each switch depends on its spike's parity check (S6, S7). If an agent fails it, that agent keeps its v0.6 output format and emits no stream-derived run events (`run.text`, `run.tool`, `run.tool_result`). `run.started` and `run.ended` come from the run supervisor and are emitted for every headless run. | Without a stream there is nothing to watch until a run ends. Keeping the reply extractor separate from the normalizer means a format change that hides watch events can't silently lose a reply (R8). |
| D21 | **Visible spawn runs the agent interactively in a tmux session on a dedicated tmux server** (`tmux -L intercom`, §7.9). Ghostty, VS Code or any other terminal is only where the human runs `intercom attach`. | tmux works in every terminal and IDE, and on Linux. The `tmux` adapter already delivers into panes. Ghostty scripting needs Ghostty ≥ 1.4 and macOS; earlier versions have none. A dedicated server keeps the daemon's sessions out of the user's own tmux server: that server's global environment and its `base-index` settings can't leak in. |
| D22 | **Watch is per device.** `intercom watch` shows only this daemon's watch events. No watch event crosses the hub. | Message bodies already cross the hub (R3). Forwarding run text and tool output would add new exposure and need new frames. A cross-device send still shows its `msg.sent` and `reply.received` on the sender's device. |
| D23 | **Visible spawns use a separate, non-prompting permission mapping** (§7.9). Each `headless_permission_mode` value maps to interactive flags that never stop to ask a human for a tool permission. This covers permission prompts only. Trust and confirmation dialogs are O10. If an agent has no such flags for a mode, a visible spawn of that agent in that mode is refused with `rejected_by_policy`. | Interactive `default` modes prompt, and a visible session is not necessarily watched. A spawn that stops on a prompt nobody answers holds a slot until `turn_timeout`. |
| D24 | **Visible spawns are same-device only.** The sending daemon refuses `visible: true` with a remote `to`. A receiving daemon refuses any transport-delivered envelope with `visible: true`. | `attach` is a local tmux command. Older daemons would silently ignore `visible` and start a headless run instead. Keeping visible spawns off the hub also means a compromised hub can't open interactive `bypass` sessions (R1). |
| D25 | **Spawns can run on another model backend** (`spawn.model`, §7.9), e.g. `glm` (GLM 5.3 Uncensored via Experiential Labs) for `codex` or `claude`. intercom sets the provider itself and keeps its own permission flags (`headless_permission_mode`, D23), never a launcher's permission bypass. The API key comes from the target machine's environment or its dotenv file, never from the message, and never appears on a command line. The model is stored on the session, so resumes use it too. | A model behind a launcher that disables every permission check would otherwise get full machine access whatever the policy says. Keys stay on each machine. |
| D26 | **The agent interface is a per-agent choice: `mcp` (default) or `cli`** (§8.4). In `cli` mode intercom registers no MCP server for that agent; the agent uses `intercom` commands through its shell, taught by a CLI variant of the skill. Hooks and the daemon are the same in both modes. | Each MCP server is a process per open session (measured on macOS: about 5 MB each and 0% CPU when idle; 16 of them on one machine) plus tool descriptions in the context of agents that load tool schemas up front. Some users would rather spend nothing until intercom is used. The daemon and hooks are what make delivery work, so they stay. |
| D27 | **`intercom agent …` is a complete agent interface for `cli` agents** (§8.4). It mirrors the seven MCP tools with the same semantics and JSON output, resolves the calling session by §6.5 with an explicit agent hint, and never falls back to the `cli` pseudo-session. Plain `intercom` commands are unchanged. | A `cli` agent must be able to do everything an `mcp` agent can, or switching modes silently removes features. Today the CLI identifies its caller from environment variables only, so inside Codex (which exports no session id) it sends as the `cli` pseudo-session. |
| D28 | **`cli` mode gives up idle push into Claude** (`claude-channel`, which needs an MCP subscription), so `cli` mode removes `ic-claude`. Claude sessions in `cli` mode receive through `stop-hook` and `tmux` only. The only other delivery difference is the wrapper footer (§8.4). | Stated so nobody builds a second push path. The trade is documented in `doctor` and the README. |
| D29 | **`intercom ask <target> <prompt>` talks to another agent and prints its answer** (§8.5). Targets: `claude`, `codex`, `google` (the Antigravity CLI, `agy`) and `glm` (Codex on GLM, D25). Each calling session keeps **one conversation per target**: the first ask starts a headless session on this machine, and later asks resume it, so the target remembers. | The user wants to prompt any vendor's agent from the session they are in and see the answer there, the way T3 Code puts several agents in one thread. Resuming one session per target is what makes follow-ups work. |
| D30 | **`ask` runs on this machine only, in the caller's folder, and needs no `spawn_roots`.** It still obeys `receive`, `deny.cwd`, `deny.names` and `headless_permission_mode`. | `spawn_roots` guards against prompts arriving from other machines. An `ask` comes from a session or person already on this machine and in that folder. The permission mode still limits what the target may do. |
| D31 | **Google is `agy`, on this machine only.** It is spawned and resumed headless with `agy -p … --output-format stream-json [--conversation <id>]`. Its hooks (S8) also make an interactive `agy` a live session that receives at turn end and through tmux. No visible spawn. | S10 showed that `agy -p` resumes a conversation by id and reports errors clearly. S8 showed that `SessionStart`, `PreInvocation` and `Stop` carry the session, the turn start and the turn end, and that `Stop` accepts a block decision. |
| D32 | **`/switch <target>` makes the target who you are talking to, inside your session.** While it's set, everything you type goes to the target through `ask`, and its reply appears as the session's answer. Mechanism: intercom's `UserPromptSubmit` hook runs the ask and returns the reply as `additionalContext`, telling the session's own agent to print it verbatim as `<target>: …`. `/switch back` (or `/switch <own agent>`) ends it. `/switch <target> <prompt>` sends one message without switching. | S10 showed that a hook that blocks the prompt shows the reply but puts your text back in the input box. The `additionalContext` route shows the reply as a normal answer, clears the input, and keeps the conversation in the session's context. The cost is a tiny turn of the session's own model to print it. |
| D33 | **`/switch` hands the target this session, not just one message** (§8.6). Each forwarded message carries the session's conversation since the last hand-off, rendered from the session's transcript: the whole conversation on the first switch, up to a size cap. | The user switches mid-task and types "continue". The target must know what "continue" refers to. A target that only gets the typed line can't help. |
| D34 | **A switched target runs with the session's own permission mode**, not `headless_permission_mode`. Claude `default`/`plan` → Codex `-s read-only`; `acceptEdits` → `-s workspace-write`; `bypassPermissions` → `--dangerously-bypass-approvals-and-sandbox`. `ask` keeps using policy (D30). | The user is in the session and chose its mode. A target that can't edit when the session can isn't "using Codex in this session". `ask` is also used by agents on their own, so it keeps the policy default. |
| D35 | **The session sees what the target did.** The hook output includes the target's activity (commands it ran, files it changed) followed by its answer, and the session's agent prints it verbatim. When the user switches back, it's all in the session's history. | The user wants to see the target work in the same session. Answer-only output hides edits and commands. |

## 3. Non-goals (v1)

Not built, and not to be built by default:

- No file/attachment transfer. Point the receiver at a git branch or path instead.
- No streaming of partial output **to the sender**. The reply arrives when the receiver's turn ends.
  `intercom watch` (§7.12) shows runs as they happen to a human on the device where they run. It
  changes nothing the sender gets back. `watch` is a CLI for humans and there is no MCP tool for it.
  An agent could still run it from a shell. That is accepted: it reads the stream, it can't steer it.
- `watch` is read-only: no typing into sessions, approving, or cancelling from it. To take over a
  visible session, use `intercom attach`. Typing or pressing Esc in an attached pane is an ordinary
  human turn or interrupt under the existing rules (§6.4, §7.4, R9).
- No step-by-step watch of sessions that aren't in a headless run (interactive and visible sessions).
  The human already sees those in their own pane, so `watch` shows only their message events.
  Deferred. Trigger: a request to follow an interactive session from `watch`. Adding it later needs
  a transcript-based producer and, probably, new `run.*` detail values. It needs no data recorded
  now.
- No visible spawn on another device (D24). Deferred. Trigger: a request to open a session on a
  remote machine. Adding it later needs a capability check between daemons and an `attach` that
  works over ssh.
- No auto-opening of terminal windows or splits (Ghostty, iTerm, IDEs). Deferred. Trigger: the user
  runs Ghostty ≥ 1.4 (scripting) and asks for it. Carrying cost zero: a new split would just run
  `intercom attach <session>`.
- No reach into Google Antigravity's built-in agent, which has no hooks or CLI that intercom can use.
  Google models are reached through the Antigravity CLI (`agy`, D31). Agents run in Antigravity's terminal (or any IDE's)
  are ordinary sessions.
- No interrupting a running turn. Delivery happens only when a session is not mid-turn (D12); the
  `stop-hook` adapter delivers *at* a turn's end, which is the boundary, not an interruption.
- No pulling of messages by the receiving agent. Messages reach a session only by delivery (§7.3);
  `peek_inbox` is read-only.
- No message cancel. A sender that stops waiting leaves the message live until it is answered or expires.
- No broadcast or group messages. One message, one recipient session.
- No web UI. CLI and MCP only.
- No Windows. macOS and Linux only.
- No agents beyond Claude Code, Codex, Gemini CLI, OpenCode and the Antigravity CLI (`agy`, D31). §6.7 says what adding one takes.
- No cross-user messaging (D10), GitHub-org gating, or contacts — v2.
- No end-to-end encryption or message signing in v1 (§10.3, R1).
- No billing or account-management UI on the hosted hub.
- No hub-less transport (e.g. daemons talking directly over Tailscale). Deferred, not rejected:
  trigger = a user who can't or won't use any hub. Carrying cost kept at zero by one rule: the daemon
  talks to the hub only through a `Transport` interface (`Connect`, `Send(frame)`, `Recv() frame`,
  `Status`), so a direct transport is a new implementation, not a refactor.

## 4. Glossary

| Term | Meaning |
|---|---|
| **User** | A GitHub account, identified by numeric `user_id`. `login` is its current display name. |
| **Device** | One signed-in installation of the daemon. Has a hub-assigned `device_id` (ULID) and a `machine` name. |
| **Machine** | A device's short name used in addresses. Unique per user, enforced by the hub (§10.4). "Machine" appears in addresses and UI; code uses `device` for the record and `machine` for the name. |
| **Session** | One Claude Code, Codex, Gemini CLI or OpenCode conversation known to a daemon. Identified by the agent's own id (`session_id`, the Claude session UUID or the Codex thread id) and a human `name`. |
| **Live / dormant** | A session is *live* while its agent process runs, *dormant* when it has ended but can be resumed headless. |
| **Turn** | One model response cycle in a session, from receiving input to stopping. |
| **Message** | One envelope addressed to one session. `kind`: `prompt` or `reply`. |
| **In-flight** | The one message a session is currently handling (D12). |
| **Session inbox** | Messages a daemon holds for a session until they can be delivered (§7.2). |
| **Hub store** | Messages held in a `UserHub` DO until the recipient device acks them. Never called "queue" in code. |
| **`codex queue`** | The Codex CLI command used by the `codex-queue` adapter. Unrelated to the hub store. |
| **Channel** | Claude Code's mechanism for an MCP server to push a message into a live session. Used only by the `claude-channel` adapter. |
| **Adapter** | Code that hands a message to a session. Listed in §7.3. |
| **Waiting (tool result)** | `{"done": false}` returned when a bounded wait elapses. Not a message status. |
| **Watch event** | One entry in the daemon's ring (§7.12), shown by `watch`. The `run.*` kinds are **run events**; the others are message and session events. Unrelated to every other "event" in this spec: hook events (§6.4), the `session_event` op, `TurnEnded` (§7.4), `deliver` frames on the subscription socket (§6.2), and lines in an agent's output stream. |
| **Visible session** | A session running in an intercom tmux pane (§7.9): `visible: true`. It starts as a visible spawn and stays visible while its agent runs. `visible` is cleared when it leaves the live states. Not related to "sessions the caller can reach" (§8.1 `list_sessions`). |
| **Re-key** | Replacing a session's provisional or pre-assigned `session_id` with the id the agent actually uses (§6.3). |

## 5. Addressing and naming

- **Grammar.** `name := [a-z0-9][a-z0-9-]{0,39}`. `ref := name | "@" hex{8,}` (an `@` ref matches
  sessions whose `session_id`, lowercased without dashes, starts with the hex). Address forms:
  `ref` · `machine/ref` · `login/machine/ref`. Input is lowercased before parsing.
- **Resolution** (by the sending daemon; §7.1): `ref` = this user, this device. `machine/ref` = this
  user. `login/machine/ref` = as written. In v1 a `login` other than your own fails with
  `rejected_cross_user` before anything is sent. A bare `ref` not found on this device fails with
  `no_such_session` (no cross-machine search). An `@` ref matching more than one session fails with
  `ambiguous_session`.
- **Session names.** Default = normalise(`basename(cwd)`): lowercase; each run of characters outside
  `[a-z0-9-]` becomes `-`; trim leading/trailing `-`; truncate to 36 chars; empty → `session`. If taken
  on this device, append `-2`, `-3`, …. Rename with `intercom name <new>` or the `set_name` tool; a
  rename to a name taken on this device is rejected. A name is released when its session is forgotten
  (§6.3). Names are unique per device, not per user.
- **Machine names.** Chosen at `intercom login` (default: normalised short hostname). The hub rejects a
  name already used by another of the user's active devices and `login` asks for another.
- **Logins** resolve to user ids through the `Directory` DO, updated at each sign-in; when a user id
  signs in with a new login, the old login's entry is deleted.

## 6. Local daemon

### 6.1 Process and files

- `intercom daemon` runs under launchd (`~/Library/LaunchAgents/ai.intercom.daemon.plist`) or a systemd
  user unit with lingering enabled (`loginctl enable-linger $USER`, done by `setup`, checked by
  `doctor`) so it survives logout on headless Linux boxes.
- Files per D17. `state.db` (SQLite, WAL) is written only by the daemon; every other mode goes through
  the socket. `config.toml`: `hub_url`, `machine`, `device_id`, `user_id`, `login` (written by
  `login`). `token` is bound to `hub_url`: if `hub_url` changes, the token is discarded and `login` is
  required, so a credential is never sent to a different hub.
- Logs: `~/.intercom/logs/daemon.log`, rotated at 10 MB × 5.

### 6.2 Socket API

`~/.intercom/daemon.sock` (0600). Newline-delimited JSON. Three connection types:

- **Request/response** (one request, one response, then close): `register`, `session_event`, `send`,
  `await`, `status`, `reply`, `peek_inbox`, `set_name`, `whoami`, `sessions`, `forget`, `devices`,
  `revoke`. A long `await` is just a request whose response comes late.
- **Subscription** (long-lived): opened by each interactive `intercom mcp` process with
  `{"op":"subscribe","agent_pid":…,"channel":bool}`. It is keyed by `agent_pid`, so it follows the pid's
  current live session through `/clear` and in-process resume (§6.3). If two subscriptions exist for one
  pid (an MCP restart), the newest wins and the older is closed. The daemon streams
  `{"op":"deliver",…}` events on it; the MCP process answers each with `{"op":"delivered","id":…}` once
  it has emitted the channel notification. Closing the connection unsubscribes. The MCP process
  resolves "my session" on every tool call (via the daemon, by pid), never once at startup.
  A subscription whose pid has no live session yet is kept open, and is bound when a session gets
  that `agent_pid` (a visible spawn's MCP process can start before the first hook joins).
- **Watch** (long-lived, v0.7): opened by `intercom watch` with
  `{"op":"watch","session":?,"thread":?,"backfill":bool,"after_seq":?,"boot_id":?}` (§7.12). Any
  number may be open at once. The client sends nothing after the request. Closing the connection ends
  the watch.

Exact request/response schemas live in `internal/sockapi/types.go` with tests; this section fixes the
set of operations and the three connection kinds. The `sessions` response includes each session's
`tmux_socket`, `tmux_pane`, `in_flight` and the in-flight sender (used by `intercom attach`). There is no `attach` socket op for that:
`OpAttach` is already the OpenCode server attach.

**Hooks never fail the agent.** `intercom hook …` always exits 0, prints nothing to stdout (except the
`stop-hook` adapter's block decision, §7.3), and gives up after 2 s if the daemon is unreachable. The
daemon reconciles missed events on restart (§6.6).

### 6.3 Sessions

Session record: `session_id` (primary key), `agent` (`claude`|`codex`|`gemini`|`opencode`), `name`, `cwd`, `origin`
(`interactive`|`spawned`), `visible` (bool, §7.9), `tmux_name` (visible spawns, §7.9), `spawn_token` (visible spawns: random, unique,
kept for the session's life, stored in `state.db`), `spawn_deadline` (visible spawns: unix time by which
the agent must join, stored in `state.db`), `tmux_pane_pid` (visible spawns), `state`, `agent_pid` (null when dormant), `channel_capable` (bool, from the
MCP subscription), `tmux` (`{socket, pane}` or null), `transcript_path`, `in_flight` (message id or
null), `in_flight_since`, `in_flight_turn_started` (bool), `handling_hops`, `handling_thread`,
timestamps. For Codex, `session_id` **is** the thread id used by `codex queue` and `codex exec resume`.

**One live session per agent process.** At most one live session has a given `agent_pid`. When a
`SessionStart` for a different `session_id` arrives from a pid that already has a live session
(`/clear`, or `/resume` of another conversation inside the same process), the previous session goes
`dormant` and the pid — together with its MCP subscription (§6.2) — is rebound to the new session.

States (daemon-local; unrelated to message status in §8.2):

| State | Meaning | Entered by | Left by |
|---|---|---|---|
| `starting` | A visible spawn's agent has been launched in tmux but no hook has joined it yet (§6.5 step 0). Counts as live for `max_visible`, but has no `agent_pid` and is skipped by the pid liveness check (§6.6). | visible-spawn launch (§7.9) | `busy` on join; `forgotten` on launch failure or when `spawn_deadline` passes |
| `idle` | Live, not in a turn | registration; `TurnEnded` in a live session | `busy` on turn start |
| `busy` | Live, in a turn | turn-start event (§6.4) or an adapter handing over a message | `idle` on `TurnEnded`; watchdog (§7.4) |
| `dormant` | Process gone, resumable | session end or dead pid, when the agent supports resume (always for Claude and Codex) and policy `resume_dormant = true` | `running-headless` on delivery; `idle` if a human resumes it interactively (a `SessionStart` with this `session_id`); `forgotten` |
| `running-headless` | A daemon-started resume/spawn run is executing | an adapter starting a headless run | `dormant` when the run exits; `idle` if a human resumes it interactively meanwhile (a `SessionStart` with this `session_id` from a non-`INTERCOM_RUN` process): the daemon kills the headless run (SIGTERM, then SIGKILL after 10 s) and fails its message with `preempted` |
| `forgotten` | Removed; name released | `intercom forget`; 14 days dormant with no activity; session end when `resume_dormant = false`; all dormant sessions when policy changes `resume_dormant` to false | — (record deleted after 7 days) |

Hooks for a `session_id` the daemon doesn't know (e.g. the daemon was down at `SessionStart`) register
it first, then apply the event. §6.5 step 0 runs before this rule: a hook that matches a visible spawn
joins it and never registers a new session.

**Re-key** (one definition, used by Codex headless spawns and by visible-spawn joins). It moves the
record's primary key, every message row whose `party` is the old id (inbound and outbound, so a
reply to a prompt sent before the join still reaches the session), and the `headless` run entry to
the new id, and sends the
hub a sync with the old id removed. It keeps `name`, `in_flight` and its fields, `tmux`, `visible`,
`origin` and `spawn_token`. If a re-key's new id already has a record, that other record first goes through
`forgotten` (failing its messages per §7.6 with `session_gone`, releasing its name). If that record
is itself live with an `agent_pid` other than the joining hook's pid, the re-key is refused, the
join fails, and the visible spawn ends as in §7.9 step 4. No adapter ever resumes a `pending-…`
id. A headless spawn that exits without producing its real id goes `forgotten`, and its message fails
with `spawn_failed`.

**Visible sessions across rebinds.** When `/clear` or an in-process resume rebinds the pid to a new
session (above), `visible`, `tmux`, `tmux_pane_pid` and `spawn_token` move to the new session. When a
session leaves the live states (`dormant`, `forgotten`), `visible` and `tmux` are cleared. `SessionEnd`
for a `forgotten` session is a no-op.

Every transition into `forgotten`, and every transition from a live state to `dormant` while a message
is in flight, fails that session's in-flight and inbox messages as defined in §7.6.

### 6.4 Registration and turn events per agent

**Claude Code** (hooks installed by `setup`, all running `intercom hook claude <event>`):

| Hook | Daemon action |
|---|---|
| `SessionStart` (`source` = `startup`) | Register new session, `idle`. |
| `SessionStart` (`source` = `resume`) | If the `session_id` is known: set live, `idle`, update `agent_pid`. Else register. |
| `SessionStart` (`source` = `clear`) | A new `session_id` in the same process: register it under the old session's `name`; the old session goes `dormant` and is renamed `<name>-<first 8 hex of its id>` (names stay unique per device). |
| `SessionStart` (`source` = `compact`) | No-op except refreshing `transcript_path`. |
| `UserPromptSubmit` | Turn start: `busy`. If a message is in flight and `in_flight_turn_started` is false, this is that message's turn (our own hand-over submitted it): set the flag. If the flag is already true and no `TurnEnded` came between, a new turn began without the old one ending: `TurnEnded` with no text for the in-flight message, then treat this as a fresh turn. |
| `Stop`, `StopFailure` | `TurnEnded` (§7.4) with the hook payload's last assistant message if present. `Stop` may also run the `stop-hook` adapter (§7.3). |
| *(transcript)* | Esc interrupts fire no `Stop` (S5). While a Claude session is `busy`, the daemon tails `transcript_path` every 5 s and an interrupt marker newer than the turn start produces `TurnEnded` with no text. The tail does **not** treat `turn_duration` as a turn end: that entry is written after the `Stop` hook, so it would end the next turn a `stop-hook` delivery just started. |

**Event ordering.** Each hook is a separate process, and on a loaded machine they can reach the daemon out of order. Every hook sends `hook_time` (when its process started). A turn start older than the last applied turn end is ignored; a turn end older than the last turn start changes no state (its text is still used for a message handed over before it). Codex fires `SessionStart` only with the first prompt after launch, so a resumed Codex TUI stays `dormant` until then. Codex runs hooks inside its app-server process; the session's `agent_pid` is the TUI when the app-server is its child, else the app-server itself (then closing the TUI doesn't end the session, and `codex queue` still reaches it).
| `SessionEnd` | `dormant` or `forgotten` per §6.3. |

**Codex** (S3): the same table applies, with Codex's events of the same names configured as
`[[hooks.<Event>]]` tables in `~/.codex/config.toml`; payloads carry `session_id` (the thread id),
`turn_id`, `transcript_path`, `cwd`, `last_assistant_message`, `stop_hook_active`. Codex has no
`source` on `SessionStart` and no `StopFailure`; it has an `Interrupt` event, which produces
`TurnEnded` with no text. Codex runs hooks only after the user trusts them once in the TUI ("Hooks need
review" → trust); `setup` says so and `doctor` checks for intercom's `trusted_hash` entries.

**Transcript markers** (S5, used by the transcript tail and restart reconciliation): Claude — a turn is
complete at a `system` entry with `subtype: "turn_duration"`; an interrupt is a `user` entry whose text
is `[Request interrupted by user]` (has `interruptedMessageId`). Codex — the rollout file
`$CODEX_HOME/sessions/YYYY/MM/DD/rollout-*-<thread_id>.jsonl`; turn completion markers are read from
its `event_msg` entries (implementation detail of the Codex transcript reader, tested against
recorded fixtures).

**Headless runs** (headless resume and headless spawn; not visible spawns, §7.9) set `INTERCOM_RUN=<message id>` and
`INTERCOM_SESSION_ID=<session_id>` in the child environment. Hook invocations that see `INTERCOM_RUN`
report nothing (the run's process exit is its `TurnEnded`), so headless runs never cause duplicate
registrations or double replies. The MCP server in such a run uses `INTERCOM_SESSION_ID` directly and
does **not** open a subscription (headless runs are never push targets).

### 6.5 Joining hooks and the MCP process to a session

Both hooks and `intercom mcp` must resolve to the same `session_id`.

0. **Visible-spawn join** (v0.7). Before anything else, and before the unknown-session rule of
   §6.3, a hook (every hook event, not only `SessionStart`) or an `intercom mcp` call looks for a
   `starting` or live visible session to join:
   - by token: `INTERCOM_SPAWN` is set and matches the `spawn_token` of a session in `starting`;
   - else by pane: some ancestor of the hook's agent process (or the process itself) has the pid
     `tmux_pane_pid` of a `starting` session;
   - else by message id: the hook's agent and `realpath(cwd)` equal a `starting` session's, and the
     first user message in the payload's `transcript_path` (or the payload's `prompt`, if any)
     contains that session's reserved `id="msg_…"`. S7 found this is the only match that works for
     Codex: its hooks run in the shared Codex app-server, outside the pane and without
     `INTERCOM_SPAWN`. The daemon reads at most the first 64 KiB of the transcript for this.

   All three matches apply only while the session is `starting`. After the join, the session is reached
   by its `session_id` like any other. `INTERCOM_SPAWN` is inherited by everything the agent starts
   from its shell, including a nested `claude -p`. A token on a hook whose payload `session_id`
   differs from a joined session's id is therefore ignored, and resolution goes on with step 1.

   For a hook on a `starting` session, the **join**, in one transaction:
   1. Re-key to the payload's `session_id` if it differs (§6.3).
   2. Set `agent_pid` and `transcript_path`, and set state `busy`.
   3. Mark the reserved in-flight message `delivered`. That is the hand-over, and it emits
      `msg.received` (§7.12).
   4. Apply the hook event itself under §6.4. Its `UserPromptSubmit` sets `in_flight_turn_started`.
      A `SessionStart` (`startup`) on a joined session never resets state or the in-flight slot.

   A token that matches no `starting` session is ignored, and resolution goes on with step 1.
   An `intercom mcp` call whose `INTERCOM_SPAWN` matches a `starting` session resolves to it, but
   `reply` and `peek_inbox` return `not_ready` until the join. After the join, MCP calls resolve by
   pid (step 3) or session id as usual.
1. If `INTERCOM_SESSION_ID` is set, use it.
2. Else, if `CLAUDE_CODE_SESSION_ID` is set (Claude exports it to hooks and MCP children, S4), use it.
3. Else, `INTERCOM_AGENT_PID` if set (wrappers and tests), else (Codex exports no session id) walk up the process tree to the nearest ancestor whose
   executable basename is `claude` or `codex` (also matching `node …/claude`/`codex` script paths
   for npm installs) and look up the live session by `agent_pid`.

An MCP process that can't resolve a session still allows `send` and `await`; the sender is then the
device's `cli` pseudo-session (§8.3). `reply`, `peek_inbox` and `set_name` return an error saying hooks
are missing and to run `intercom setup`.

### 6.6 Liveness and restart

- Every 30 s the daemon checks `agent_pid` of live sessions; a dead pid is treated as `SessionEnd`.
  `starting` sessions have no pid and are skipped. They are handled by their `spawn_deadline`, also
  on daemon start (§7.9).
- On daemon start: re-check every live session's pid (dead → `SessionEnd`). For each live session with
  an `in_flight` message, scan its transcript for a turn that completed after `in_flight_since`; if
  found, emit `TurnEnded` with that turn's final assistant text (so a `Stop` missed while the daemon was
  down still produces the reply). Running-headless sessions whose child is gone go `dormant` and their
  in-flight message fails with `adapter_error`. Then resend the outbox (§7.10).

### 6.7 Supported agents

Each agent has a profile (`internal/daemon/agents.go`): how its events reach the daemon, how a message is
handed to a live session, and how a closed session is resumed.

| Agent | Events | Live hand-over | Turn-end hand-over | Closed session | Notes |
|---|---|---|---|---|---|
| Claude Code | hooks (§6.4) | `claude-channel` (with `ic-claude`), `tmux` | `stop-hook` | `claude -p --resume` | interrupts via transcript tail |
| Codex | hooks (§6.4, S3) | `codex-queue`, `tmux` | `stop-hook` | `codex-queue` while its app-server holds the thread, else `codex exec … resume` | hooks need one-time trust |
| Gemini CLI | hooks in `~/.gemini/settings.json` (`hooksConfig.enabled`): `SessionStart`, `BeforeAgent`→turn start, `AfterAgent`→turn end (`prompt_response` is the text), `SessionEnd` | `tmux` | `stop-hook` (`AfterAgent` block); the continuation fires `BeforeAgent` again, so the hand-over waits for it | `gemini -p …` with `--resume <id>`, or `--session-id` to spawn; output format per §7.9 (`-o json` until S6 passes, then `-o stream-json`) | verified against @google/gemini-cli 0.71.1 source and unit tests; not yet run live (needs a Google login) |
| OpenCode 2.x | the shared background service's event stream (`/api/event`), found via `~/.local/state/opencode/service.json`: `session.execution.started`/`succeeded`/`failed` | `opencode-queue` (`POST /api/session/{id}/prompt`, `delivery: "queue"`) | — | `opencode-queue` while the service runs (closing a TUI doesn't end its session), else `opencode run --session` | final text from `/api/session/{id}/message`; no plugin or setup needed beyond the MCP server |
| OpenCode 1.18 | same API on the TUI's own server | as above | — | as above | start with `ic-opencode` (`intercom launch opencode`), which sets the port and server password and attaches it |

Adding an agent needs: a way to learn session id, cwd, turn start and turn end with the final text
(hooks, an event stream, or a transcript); a way to hand over a message (native queue, stop-hook block,
push, or tmux as a last resort); and, for closed sessions, a headless resume command. Agents with only an
MCP client can still **send** (the `intercom mcp` tools work anywhere) but can't receive.

## 7. Messages

### 7.1 Envelope

```json
{
  "v": 1,
  "id": "msg_01JD…",            // "msg_" + ULID, generated by the sending daemon
  "kind": "prompt",             // or "reply"
  "from": {"user_id": 123, "login": "nolanmak", "machine": "air", "session": "web", "session_id": "…"},
  "to":   {"login": "nolanmak", "machine": "legion", "session": "jarvis-fix", "session_id": null},
  "in_reply_to": null,          // prompt id, for kind=reply
  "thread": "msg_01JD…",        // see §7.7
  "hops": 0,                    // see §7.7
  "want_reply": true,
  "ttl_s": 86400,
  "expires_at": null,           // set by the hub on first receipt, or by the sending daemon for local routing
  "created_at": "2026-11-28T20:00:00Z",
  "spawn": null,                // {"agent":"claude"|"codex"|"gemini"|"opencode","cwd":"/abs/path","visible":true?} for spawn requests (visible: same-device only, D24)
  "body": "…"
}
```

- **Who fills what.** The sending daemon fills everything except `expires_at` for hub-routed
  messages. The hub **overwrites** `from.user_id`, `from.login` and `from.machine` from the
  authenticated device, and resolves `to.login` itself via `Directory` (there is no sender-supplied
  `to.user_id`). For local routing the daemon fills `from` from `config.toml`; before first sign-in it
  uses `user_id: 0, login: "local"`, and only same-device routing is possible.
- `to.session` is a resolved name or `@ref`; `to.session_id` is set instead when known (replies always
  set it, §7.5). Receivers resolve by `session_id` first, then name.
- `ttl_s`: default 86400, min 60, max 604800; out of range → rejected by the sending daemon.
- Unknown fields are ignored; an unknown `v` is rejected with an `error` frame (§9.2).

### 7.2 Session inbox

- The receiving daemon commits each accepted message (after dedup by `id` and policy check, §10.2) to
  the target's session inbox, then acks it to the hub (D14, D18).
- Inbox order is arrival order. A message is delivered when the session has no in-flight message
  (D12) and an adapter can take it (§7.3).
- A message still in the inbox at `expires_at` fails with `expired`.

### 7.3 Delivery adapters

`Deliver(session, message) (handedOver bool, err error)`. The daemon picks the adapter **at delivery
time** from the session's current state, in this order:

| State | Adapter (first available) | Available when | Hand-over |
|---|---|---|---|
| `idle` | `claude-channel` | Claude session has an MCP subscription with `channel: true` | `deliver` event to the subscribed MCP process, which emits `notifications/claude/channel` with `content` = the wrapped message and `meta` = `{msg_id, sender}` (§7.8); a push before the client's `notifications/initialized` is dropped by Claude (S1), so the MCP process holds `deliver` events until initialized; hand-over = the MCP's `delivered` ack |
| `idle` | `codex-queue` | any live Codex session (S2: works for a normally launched TUI) | `codex queue --thread <session_id> --message <wrapped>`; exit 0 = hand-over |
| `idle` | `tmux` | `tmux` recorded, pane exists, pane's process tree contains `agent_pid` | `tmux -S <socket> load-buffer -` (wrapped text on stdin) then `paste-buffer -p -t <pane>` (bracketed paste, so newlines don't submit) then, after 300 ms (a faster Enter is swallowed as part of the paste, S2), `send-keys -t <pane> Enter` |
| `busy` | `stop-hook` | always, for live Claude and Codex sessions (both accept a `Stop` block decision, S3/S5) | when that turn's `Stop` hook runs and the inbox is non-empty, the hook prints `{"decision":"block","reason":<wrapped message>}`; the session continues with it as its next input. Two-phase: the daemon *reserves* the message (10 s lease) and returns it to the hook; the hook writes it to stdout, flushes, then sends `{"op":"printed","id":…}`; only that confirmation commits the hand-over. A lease that expires unconfirmed returns the message to the inbox. (If the confirmation alone is lost, the message may be delivered twice; accepted, R6.) |
| `dormant` | `codex-queue`, then `claude-resume` / `codex-resume` | Codex: `codex queue` succeeds (a closed Codex TUI usually leaves the thread loaded in its app-server, which then owns it and makes a headless resume fail with "active writer"); otherwise policy `resume_dormant = true` and fewer than `max_headless` runs active | queue: as for idle sessions; headless: start the run (§7.9), hand-over = process started |
| spawn request | headless: the agent's resume adapter in spawn mode; `visible-spawn` when `spawn.visible` | §7.9 | headless: process started; visible: the join (§6.5 step 0). `visible-spawn` is not retried: any launch failure fails the message once with `spawn_failed` |

- **`stop-hook` ordering.** The `Stop` hook makes one socket call; the daemon first processes
  `TurnEnded` for the current in-flight message (clearing it and capturing its reply, §7.4–7.5), then,
  if the inbox has a deliverable message, hands it over through the hook's response. At a turn end
  `stop-hook` is preferred over the push adapters: it is immediate and needs no extra process. So D12 holds: the slot is empty at the instant of hand-over.
  The hook still blocks when Claude's `stop_hook_active` is true; the loop is bounded by the inbox.
- On hand-over the daemon sets `in_flight`, `in_flight_since`, `handling_hops`, `handling_thread`, sets
  state `busy` (or `running-headless`) **in the same transaction**, and marks the message `delivered`.
  This closes the gap between hand-over and the agent's own turn-start hook.
- If no adapter is available the message waits in the inbox. If an adapter returns an error, the
  message stays in the inbox, the error is logged, and the next attempt happens on the next state
  change or after 30 s; after 3 failed attempts it fails with `adapter_error`.
- An idle live Codex session with no `codex-queue` and no `tmux`, or an idle live Claude session with
  no channel subscription and no `tmux`, can only receive via `stop-hook` at its next turn end. `intercom sessions` shows each session's currently available adapters so this is visible.

### 7.4 Turn end and the watchdog

`TurnEnded(session_id, text?)` producers: the `Stop`/`StopFailure` hooks (Codex equivalent per S3),
the transcript tail (§6.4), a second turn start without a turn end (§6.4), restart reconciliation
(§6.6), and the exit of a daemon-started headless run (text = the run's result, §7.9). It clears
`in_flight` and `in_flight_turn_started`, sets state `idle` (or `dormant` after a headless run), and
runs reply capture (§7.5) for the in-flight message.

**Watchdog** (live sessions only; `running-headless` is covered by `headless_timeout`): if a message
has been in flight longer than `turn_timeout` (policy, default 30 min), the daemon fails it with
`turn_timeout` and clears the slot. It does **not** change the session's state: if the turn is in fact
still running, the session stays `busy` and nothing new is pushed until a real turn end is seen.

### 7.5 Replies

- **Explicit.** The handling session calls `reply(text)` (the message id defaults to its in-flight
  message; an explicit `message_id` is allowed and must be a message delivered to this session within
  its TTL). One explicit reply per message; a second returns an error. Replying to a message with
  `want_reply: false` returns an error.
- **Automatic (D8).** On `TurnEnded` for an in-flight message with `want_reply: true` and no explicit
  reply, the daemon sends the turn's final assistant text (from the hook payload, else the last
  assistant entry in `transcript_path`, else the headless run's result) prefixed by
  `[auto-reply: final message of the turn]`. If there is no text (interrupt, failure, watchdog), the
  message instead fails with `turn_ended_without_reply` (or `turn_timeout`).
- **Size.** A reply body over 32 KiB is cut to fit, ending with
  `…[truncated by intercom; full text in <transcript_path> on <machine>]`.
- **Routing.** A reply envelope has `kind: "reply"`, `in_reply_to` = the prompt id,
  `to` = the prompt's `from` including `session_id`, `thread` = the prompt's thread, `hops` = the
  prompt's hops, `want_reply: false`. Replies are not subject to the hop limit.
- **Routing through the hub.** Replies are routed to the *device* only (`to.machine`); the hub skips
  session resolution for `kind: reply` (§9.3). The sending daemon matches a reply by `in_reply_to`, so
  replies to the `cli` pseudo-session, to renamed sessions and to forgotten sessions all arrive.
- **On arrival at the sending daemon** the reply is stored against the prompt id and the prompt's
  status becomes `replied` (D13), also if it was `expired` (the one allowed backward move, §8.2). From
  then on `await`/`status` return it, every time they are asked.
- **Delivery of a reply into the original sender session** (so an agent that didn't wait still hears
  back):

  | Sender session | What happens |
  |---|---|
  | blocked in `send`/`await` for this id | returned as the tool result; not delivered |
  | live, not blocked | delivered via §7.3 after a 120 s grace period unless an `await` collected it first |
  | dormant | not delivered (a reply never triggers a headless resume); kept for `await`/`status` |
  | forgotten, or the `cli` pseudo-session | not delivered; kept for `status` |

  Replies count toward no rate limit, are not hop-checked, and pass the same local policy checks as
  prompts (§10.2); a reply rejected by policy is kept for `status` and nothing is reported back to the
  replier.

### 7.6 Failure when a session goes away

When a session goes `forgotten`, or a live session dies (pid gone / `SessionEnd`) with a message in
flight: the in-flight message fails with `session_gone` (unless it already failed, e.g. with `spawn_failed` in §7.9, which sets its reason first); inbox messages fail with `session_gone` if the
session is `forgotten`, and otherwise stay queued (a dormant session can still be resumed for them).

### 7.7 Threads, hops, loops, limits

- `thread`: a prompt sent while the sender is handling a message inherits `handling_thread`; otherwise
  `thread` = its own id. Replies carry the prompt's thread.
- `hops`: a prompt sent while handling a message gets `handling_hops + 1`; otherwise 0. A prompt with
  `hops > 8` fails at the sending daemon with `hop_limit`. A delivered reply sets the recipient's
  `handling_hops` to the reply's hops.
- **Wait-cycle rule** (enforced by the receiving daemon, which knows its own sessions' waits): a
  session is *waiting in thread T* while it has a non-terminal prompt in thread T that it sent with
  `wait: true`. A prompt in thread T that arrives for a session waiting in T fails immediately with
  `would_deadlock`. This catches A→B→A and A→B→C→A alike, across devices. (To answer the session you
  are handling, use `reply`.)
- Rate limits (sliding 10-minute windows, counting prompts only): sender session 30 (sending daemon),
  receiver session 60 (receiving daemon), user 600 (hub, cross-device only). Failure `rate_limited`
  with `detail` = `sender` | `receiver` | `user`.

### 7.8 What the receiving agent sees

```
<intercom-message id="msg_…" from="nolanmak/air/web" kind="prompt" reply="requested">
…body…
</intercom-message>
Reply with the intercom `reply` tool, or end your turn and your final message is sent back automatically.
```

- `reply="requested"` with the footer above when `want_reply: true`; `reply="none"` with footer
  `No reply is expected.` otherwise.
- Replies render as `kind="reply" in-reply-to="msg_…"` with footer `This answers your message msg_…;
  no reply is expected.`
- Reserved attribute for v2: `trust` (§13). v1 never emits it.

### 7.9 Headless runs (dormant resume and spawn)

- **Claude:** `claude -p --resume <session_id> --output-format stream-json --verbose --permission-mode <mode>
  "<wrapped>"`. Spawn uses `--session-id <new uuid>` instead of `--resume`. This is the `stream-json`
  form, used once S7 passes; until then it is `--output-format json` (D20). Reply text is the `result`
  field of the last line with `"type":"result"`. The run gets `TurnEnded` with no text (→ failure per
  §7.5) if `is_error: true`, there is no result line, or the exit is non-zero.
- **Gemini:** `gemini -p "<wrapped>" <approval flags>` plus `--resume <session_id>`, or
  `--session-id <new uuid>` to spawn. Output is `-o json` (reply = `response`): S6 has not run, so
  `streams = false`. When S6 passes, this bullet gets the `-o stream-json` event names and reply
  rule. An error result, no result, or a non-zero exit gives `TurnEnded` with no text.
- **OpenCode:** as implemented: `opencode run --format json [--session <id>]`. Reply text is the last
  assistant message in the stream. `streams = false` until a normalizer with recorded fixtures exists.
  Its output already streams, so adding one needs no format change.
- **Spike results as profile fields:** `streams` is true for `claude` and `codex`. `visibleSpawn` is
  true for `claude` and `codex`.
- **Line reader** (all agents): one reader per run splits stdout into lines (max 64 MiB per line, as
  in v0.6). Each line goes to the id extractor, the reply extractor's buffer and the normalizer. A line
  over the limit ends reading, and the run gets `TurnEnded` with no text.
- **Codex:** resume = `codex exec --json --skip-git-repo-check -o <tmpfile> <sandbox flags> resume
  <session_id> "<wrapped>"` (exec-level flags go before `resume`, which rejects `-s`); spawn = `codex exec --json --skip-git-repo-check -o <tmpfile> <sandbox flags>
  "<wrapped>"`. Reply text = contents of `<tmpfile>`; non-zero exit or empty file → `TurnEnded` with
  no text. A spawned Codex session is registered under a provisional id `pending-<ulid>` and re-keyed
  when the first `--json` line `{"type":"thread.started","thread_id":…}` arrives.
- `headless_permission_mode` mapping (headless runs; Gemini as implemented: `default`/`edits`/`bypass` → `--approval-mode default`/`auto_edit`/`yolo`; S7 found that the installed Claude still accepts `--permission-mode default` headless, although its `--help` no longer lists it. If a later version rejects it, Claude `default` becomes `--permission-mode dontAsk`, which also denies without asking): `default` → Claude `--permission-mode default`, Codex
  `-s read-only`; `edits` → Claude `--permission-mode acceptEdits`, Codex `-s workspace-write`;
  `bypass` → Claude `--permission-mode bypassPermissions`, Codex
  `--dangerously-bypass-approvals-and-sandbox`.
- `headless_permission_mode` values are an explicit per-agent mapping table (filled from S2/S5); an
  unknown value refuses the run (`rejected_by_policy`), never falls back to a permissive mode.
- Run in the session's `cwd` with env per §6.4. Policy: `headless_permission_mode` (default
  `default`: actions needing approval are denied and the agent reports that), `headless_timeout`
  (default 30 min, then the process is killed → `turn_timeout`), `max_headless` (default 2 concurrent
  per device; extra deliveries wait).
- **Spawn:** `send` with `spawn: {agent, cwd, visible?}` (`agent` ∈ `claude`|`codex`|`gemini`|`opencode`;
  `visible` absent = false) and `to` = a **device address** (`machine` or
  `login/machine`; for spawn only, `to` names a device, not a session; empty `to` = this device). The
  hub skips session resolution when `spawn` is set (§9.3). If `max_headless` runs are active, the spawn
  waits in a per-device spawn queue (FIFO, same TTL rules).
  The target daemon resolves `cwd` with `realpath`; it must be inside a `realpath` of an entry in
  policy `spawn_roots` (default empty = spawning disabled), else `rejected_by_policy`. A cwd that
  doesn't exist → `spawn_failed`. The new session is registered (`origin: spawned`, name per §5) before
  the run starts, and its address is returned to the sender in the status (§8.2). After the run it is
  `dormant` like any other.
- Resume is only started for `dormant` sessions. If a human resumes the session interactively while a
  headless run is going, the headless run is killed (§6.3 `running-headless`), so the two never keep
  running together. (S5 verifies that resume keeps the `session_id`.)

**Model backends** (`spawn.model`, D25). Known models: `glm` (alias `glm-5.3-uncensored`), for `codex` and `claude`. An unknown model, an unsupported agent or a missing key → `spawn_failed`, checked before anything starts. Codex gets `-c model_provider="explabs"`, the provider settings and `-m glm-5.3-uncensored`, with the key in `EXPLABS_API_KEY`. Claude gets `--model glm-5.3-uncensored` and `ANTHROPIC_BASE_URL`/`ANTHROPIC_API_KEY`. Headless runs pass the key in the process environment. Visible spawns write it to a 0600 file that the prompt wrapper sources and deletes.

**Visible spawn** (`spawn.visible: true`; D21, D23, D24).

Checks, in this order (the first that fails decides the reason):
1. `to` is not this device → `rejected_by_policy` (D24). The sending daemon checks this before
   anything is sent. A receiving daemon refuses a transport-delivered `visible: true` the same way.
2. The agent's profile does not allow visible spawn → `spawn_failed`, with detail
   `visible spawn not supported for <agent>`. This always applies to `opencode`, and to any agent
   whose spike (S6/S7) did not pass.
3. The existing `policy.CheckSpawn`, exactly as for a headless spawn: `receive`, `deny.cwd`,
   `deny.names`, a cwd that doesn't exist (→ `spawn_failed`), and `spawn_roots` containment
   (→ `rejected_by_policy`).
4. Live visible sessions are already at `max_visible` → `rejected_by_policy` (detail
   `max_visible`). There is no queue.
5. No non-prompting flags for this agent and mode, i.e. a blank cell in the table below
   → `rejected_by_policy` (detail `no non-prompting flags for <mode>`).
6. `tmux` missing or older than 3.2, or `exec.LookPath(agentBin(agent))` fails → `spawn_failed`.

**Agent profile fields** (§6.7, `agents.go`): `streams` (D20) and `visibleSpawn`, plus the
interactive flag table below. They are set in code from the S6/S7 results for the agent versions
tested. `doctor` prints them.

Interactive permission mapping (D23; filled in by S6/S7, and a blank cell means refused):

| Mode | Claude | Codex | Gemini |
|---|---|---|---|
| `default` | `--permission-mode dontAsk` (S7: denies without asking) | `-a never -s read-only` (S7: denies without asking) | (S6 not run) |
| `edits` | (S7: no non-prompting mode; refused) | `-a never -s workspace-write` | (S6 not run) |
| `bypass` | `--permission-mode bypassPermissions` | `--dangerously-bypass-approvals-and-sandbox` | (S6 not run) |

Steps:
1. **Register**, in one transaction:
   - Create the session with `origin: spawned`, `visible: true` and state `starting`. Its name follows
     §5. It gets a new `spawn_token`, `spawn_deadline` = now + 60 s and `tmux_name` =
     `ic-<name>-<first 8 hex of spawn_token>`.
   - `tmux_name` is stored before launch. It is the spawn's durable launch identity:
     `tmux -L intercom has-session -t =<tmux_name>` finds the pane even if the daemon stopped before
     step 2 stored the pane ids, so deadline, restart and `forget` cleanup always have a target.
   - `session_id` = a new UUID for Claude and Gemini (passed as `--session-id`), else a provisional
     `pending-<ulid>`.
   - Reserve the slot: `in_flight` = this message, `in_flight_since` = now, and
     `in_flight_turn_started` = false. The message stays `at_device`. It is not `delivered` yet.
   - Inbox expiry (§7.2) does not apply to a reserved message, because `spawn_deadline` bounds it.

   Emits `session.spawned`.
2. **Launch.** The command is an argv, never a shell string built from message text. The run, with
   stored `tmux_name`:

   `tmux -L intercom new-session -d -P -F '#{socket_path} #{pane_id} #{pane_pid}' -s <tmux_name> -c <realpath cwd> -- /bin/sh -c 'p=$(cat "$1"); rm -f "$1"; shift; exec "$@" "$p"' sh <prompt file> /usr/bin/env -u INTERCOM_RUN -u INTERCOM_SESSION_ID INTERCOM_SPAWN=<token> PATH=<daemon PATH> [CODEX_HOME=…] <absolute agent bin> <agent args>`

   - The `-L intercom` server is started with `remain-on-exit on`, so a pane whose agent exits at
     once is kept for step 4 to capture and kill.
   - The wrapped prompt goes through a 0600 temp file, which the shell reads and deletes. tmux
     command messages are small (around 16 KiB) and a prompt can be 32 KiB.
   - Agent args:
     - Claude: `--session-id <id> <D23 flags>`. Plain `claude`, never `ic-claude`: its
       dev-channels warning would block a pane nobody is watching.
     - Codex: `<D23 flags>`.
     - Gemini: `--session-id <id> <D23 flags> -i` (shape confirmed by S6).
   - Store `tmux_socket`, `tmux_pane` and `tmux_pane_pid` from the `-P` output.
   - If `new-session` fails: fail the message with `spawn_failed` (detail = tmux's error), then the
     session goes `forgotten`.
   - If the session is no longer `starting` when `new-session` returns (a `forget` ran meanwhile),
     the daemon kills the session it just created. A completed `forget` therefore never leaves a
     pane behind.
3. **Join.** The agent's first hook (or the pane-pid match) joins the session (§6.5 step 0). That is
   the hand-over: `delivered`, state `busy`, `msg.received`. From then on the turn ends normally, and
   `TurnEnded` and the reply follow §7.4–7.5.
4. **No join by `spawn_deadline`.** Causes include broken hooks, a crash or a first-launch dialog.
   The daemon then does these in order:
   1. Capture the pane's last 40 lines with `capture-pane -p`.
   2. Fail the message with `spawn_failed`. The detail is `agent did not register`, followed by the
      captured text cut to 2 KiB, or `(no pane)` if the pane is gone, so the human sees what the
      agent was showing.
   3. Kill the tmux session, using the socket and pane read before step 4 began.
   4. The session goes `forgotten`.

   The already-failed message is not touched by §7.6. Other messages in that session's inbox fail
   with `session_gone`.
5. **After the join** it is an ordinary live session. Later messages go through the normal adapters
   (§7.3). The human can `intercom attach` and type into it. It ends like any interactive session
   (the agent exits → `SessionEnd` → `dormant` per §6.3, which clears `visible`). Because of
   `remain-on-exit`, the pane outlives the agent, so the daemon kills the tmux session before it
   clears the tmux fields, on every exit from the live states and not only on `forget`. A dormant former
   visible session is resumed headless like any other, and that run counts toward `max_headless`.
   - `intercom forget` on a visible session (`starting`, `idle` or `busy`) does three things in
     order:
     1. Read its `tmux_socket`, `tmux_pane` and `tmux_name`.
     2. The session goes `forgotten`. That fails its messages per §7.6 and clears the tmux fields.
     3. `tmux -S <socket> kill-session -t <pane>` runs with the values read in step 1. If the pane
        ids were not stored yet, `tmux -L intercom kill-session -t =<tmux_name>` runs instead. A
        failed kill is logged.
   - Nothing ends it on a timer.
- **Daemon restart** (§6.6): for each `starting` session, the daemon first checks whether the agent
  ran while it was down. Hooks that fired then were lost (they give up after 2 s):
  - **Claude and Gemini (known id):** the agent's transcript or session file for that id exists, and
    an agent process is in the pane's process tree. The daemon then joins it (§6.5 step 0, with the
    agent's pid). The hand-over is now. The turn may already be running or finished, and §6.6
    transcript reconciliation then produces its `TurnEnded`.
  - **Codex (provisional id):** the daemon scans `$CODEX_HOME/sessions/` for rollout files created
    after the registration time whose first user message contains this message's `id="msg_…"`
    (§7.8 wrapper). One match gives the thread id. With it the daemon joins the session, and §6.6
    transcript reconciliation recovers a turn that already finished. With no match, it waits for
    the next hook up to the deadline. The same message-id match is used for Claude and Gemini
    transcripts.

  A session that has not joined by `spawn_deadline`, or whose pane is gone, is handled as in step 4.
  Its deadline is extended by 60 s from daemon start if it would otherwise expire within the first
  10 s after the restart.
- `max_visible` counts sessions with `visible: true` in `starting`, `idle` or `busy`.
- **`starting` and the "live" rules.** The rules that apply to it: `max_visible`, `attach`, `forget`
  (with the tmux kill above), and inbox delivery (the inbox waits). The rules that skip it: the pid
  liveness check, transcript reconciliation (only after a join), and the watchdog (`in_flight_since`
  is set, but `spawn_deadline` fires first).

### 7.10 Outbox (sending daemon)

Every prompt and reply a daemon sends to the hub is first committed to its outbox. Status `sent` =
written to the socket. Unacked outbox entries are resent, in order, after every reconnect and on
daemon start. The hub answers a duplicate `id` with the same `ack` again (§9.3), so resending is always
safe. An outbox entry not acked by `created_at + ttl_s` is marked `expired`. Local routing writes
straight to the target session's inbox in the same transaction and needs no outbox.

### 7.11 Daemon retention

Seen message ids (for dedup), the message log, stored replies and status: kept 14 days (above the
7-day maximum TTL), then purged daily. The watch ring (§7.12) is memory-only and starts empty after a
daemon restart. `watch` is not a message history. Use `status <id>` for that.

### 7.12 Watch events and `intercom watch` (D19, D22)

**Event shape** (`internal/sockapi/types.go`, with tests):
`{seq, ts, session_id, session, agent, kind, msg_id?, thread?, peer?, text?, tool?, detail?}`.
- `seq` counts up from 1 for the life of the daemon process.
- `ts` is RFC 3339 UTC with milliseconds.
- `session` is the local session's name at emit time. `session_id` is the id at emit time. Events
  are never rewritten after a re-key, so use `msg_id` to correlate across one.
- `agent` is the agent, or `cli` for the `cli` pseudo-session (then `session_id` is null and
  `session` is `cli`).
- `peer` is the other party's full address (`login/machine/name`).
- `run.*` and `session.spawned` carry the `msg_id` and `thread` of the message being run or spawned.

**Kinds** (closed list). Each event is from the point of view of the local session in `session`, so
one exchange between two local sessions shows up once on each side.

| Kind | Emitted when (one place each) | Carries |
|---|---|---|
| `msg.sent` | a local session (or `cli`) sends a prompt: the sending daemon commits `created`. Rejections before `created` (`too_large`, `hop_limit`, `no_such_session`, …) emit nothing | `peer` = recipient, `text` = body |
| `msg.received` | the commit of a prompt's `delivered` transaction for a local session. stop-hook: at the `printed` confirmation. Headless: at run start. Visible: at the join. A redelivery (R6) emits again | `peer` = sender, `text` = body |
| `reply.sent` | a local session's reply envelope (explicit or auto) is committed to the outbox or local inbox | `peer` = original sender, `text` |
| `reply.received` | a reply is stored at this (sending) daemon and the prompt's status becomes `replied`, also from `expired` | `peer` = replier, `text` |
| `msg.failed` | a failure this daemon decides, for its local session. Sending daemon: when its status record goes to `failed` or `expired` (including hub or receiver `status` frames applied to it). Receiving daemon: when it fails or expires a message for its local session (policy, inbox expiry, `session_gone`, `spawn_failed`, …). A cross-device failure can therefore show on both devices, each for its own session | `peer`, `detail` = failure reason, or `expired` |
| `session.spawned` | a spawn's session is registered, after the policy checks and before launch | `detail` = `headless` or `visible` |
| `run.started` / `run.ended` | the run supervisor (`startHeadlessRun`) starts the process / sees it exit, before `TurnEnded` is processed | `run.ended` `detail`: `ok` (reply text obtained), `no_text`, `timeout` (killed at `headless_timeout`; the message fails with `turn_timeout`) or `preempted` |
| `run.text` | assistant text in a headless run's stream | `text` |
| `run.tool` | the run calls a tool | `tool`, `text` = arguments summary |
| `run.tool_result` | a tool call finishes | `tool` (if the normalizer knows it), `text` = output |

- **Order for a local headless spawn** (pinned by 4c): `msg.sent`, `session.spawned`, `msg.received`,
  `run.started`, run events, `run.ended`, `reply.sent`, `reply.received`.
- **Run events** come only from daemon-started headless runs. A session that isn't in a headless run
  (interactive or visible) only ever emits message and session events.
- **Normalizer.** There is one instance per run, and it may keep state (for example a tool-call id
  mapped to its name). It is tested against recorded fixtures per agent. One fixture set per agent
  (`internal/daemon/testdata/<agent>/`) feeds both the normalizer tests and the reply-extractor tests.
  Unknown lines are dropped and counted. When a run ends, if the count is non-zero, the daemon logs
  one `daemon.log` line with the agent, its version and the count, and no content.
- **Control frames** are sent only on a watch connection. They are never stored in the ring, have no
  `seq`, ignore filters, and the client never updates its last `seq` from them:
  - `{"kind":"watch.hello","boot_id":…,"seq":<newest seq>}` is sent first. `boot_id` is random per
    daemon process.
  - `{"kind":"watch.dropped","detail":"<n>"}` means n events were dropped from this connection's
    buffer.
  - `{"kind":"watch.gap"}` means `after_seq` is older than the oldest event still in the ring.
- **Watch op.** `session` is a §5 ref. The daemon resolves it once to a `session_id` (unknown or
  ambiguous → error response) and follows that session through re-keys. The ring keeps an in-memory
  alias map from each old id to its new one (lost on restart, like the ring), so the filter, and
  backfill, match events stored under any earlier id of that session. `thread` matches the event's
  `thread`. `backfill` defaults to true. If `boot_id` is given and differs from the current one,
  `after_seq` is ignored. Backfill sends the matching ring events (`seq > after_seq` when given) from
  a snapshot, before any live event and outside the send buffer.
- **Limits** (named Go constants, overridable in package tests): `text` is cut to 4,096 bytes on a
  rune boundary, ending `…[truncated]` inside that limit. The ring holds the newest 5,000 events. Each
  connection's live send buffer holds 1,000. When the buffer is full, the daemon drops the oldest
  unsent events and queues one `watch.dropped`. A slow watcher never blocks the daemon or a run.
- **Privacy.** The ring holds prompts, replies, tool arguments and tool output in daemon memory. It
  is served only on the 0600 socket, so only the same user can read it. Tool output is content
  `state.db` never holds. Events are never written to `daemon.log` and never sent to the hub (D22).
  v0.7 adds no message or tool content to `daemon.log`. The v0.6 500-character stderr excerpt for a
  failed headless run stays. What a user does with `watch --json` output is up to them.

## 8. Interfaces

### 8.1 MCP tools (`intercom mcp`)

| Tool | Args | Returns |
|---|---|---|
| `list_sessions` | `machine?` | sessions the caller can reach: address, agent, state, available adapters, cwd, last activity, `device_online`, `visible` (this device's sessions only; not carried by `SessionInfo` over the hub) |
| `send` | `to`, `prompt`, `want_reply?` (default true), `wait?` (default true), `wait_s?`, `spawn?` (`{agent, cwd, visible?}`, §7.9) | `{id, status, done, reply?, failure?, spawned_address?, attach?}`. `spawned_address` arrives in the receiving daemon's `delivered` status (headless) or with the registration (visible, same device), and is stored with the message, so `await` and `status` return it from then on. `attach` = `intercom attach <spawned name>`, for visible spawns only |
| `await` | `id`, `wait_s?` | same shape |

`wait_s` default 50, clamped to `[1, 600]`. Claude's MCP tool timeout is far above that; Codex's
default is 60 s per server, so `setup` sets `tool_timeout_sec = 660` on the intercom server (S2).
| `reply` | `text`, `message_id?` | `{ok}` |
| `peek_inbox` | — | messages waiting for this session (read-only; does not deliver) |
| `set_name` | `name` | `{address}` |
| `whoami` | — | this session's address and signed-in user |

`wait: false` ignores `wait_s` and returns immediately. `done` is true when the status is terminal.
`failure` = `{reason, detail?}`. `want_reply: false` with `wait: true` returns when the message is
`delivered`.

### 8.2 Message status (sending daemon, D13)

```
created → sent → stored_at_hub → at_device → delivered → replied
                                                        ↘ (want_reply:false) terminal at delivered
any non-terminal → failed(reason) | expired
```

Exactly one producer per status: `sent` — sending daemon (written to socket); `stored_at_hub` — the
hub's `ack` frame; `at_device` — the hub's `status` frame, sent when the target device acks;
`delivered` and `failed` (receiver-side reasons) — the receiving daemon's `status` frame; `failed`
(hub-side reasons) and `expired` while stored — the hub; `replied` — arrival of the reply (§7.5).
Statuses move forward only; late or duplicate events are ignored, except that a reply moves `expired`
to `replied`. Local routing goes `created → at_device → …`. Terminal: `replied`, `delivered` (when
`want_reply: false`), `failed`, `expired`.

**Expiry** applies only to messages not yet delivered: the hub expires stored ones at `expires_at`;
the receiving daemon expires inbox ones at `expires_at`; the sending daemon expires outbox entries
(§7.10) and, as a backstop, any message still before `delivered` at `created_at + ttl_s + 5 min`.
A delivered message ends by reply, `TurnEnded` failure, or the watchdog, never by TTL.

Failure reasons (closed list): `no_such_session`, `ambiguous_session`, `session_gone`,
`rejected_by_policy`, `rejected_cross_user`, `rate_limited`, `too_large`, `hop_limit`,
`would_deadlock`, `adapter_error`, `spawn_failed`, `preempted`, `turn_timeout`,
`turn_ended_without_reply`, `device_revoked`.

### 8.3 CLI

`intercom login [--hub URL] [--machine NAME] | logout | setup [--dry-run] | doctor | daemon | sessions |
send <to> <prompt|-> [--wait] [--timeout DUR] [--no-reply] [--spawn-agent A --spawn-cwd DIR [--visible]] |
status <id> | inbox [<session>] | name <new> | forget <session> | devices | revoke <machine> | mcp |
hook <agent> <event> | watch [--session REF] [--thread ID] [--no-backfill] [--json] [--full] | attach <session>`

- `--spawn-agent` and `--spawn-cwd` go together, and `--visible` needs both. Anything else is a usage
  error (exit 2).
- `watch` prints one line per event: `HH:MM:SS <session> (<agent>) <glyph> <text>`.
  - One color per agent. No color when stdout isn't a TTY or `NO_COLOR` is set.
  - Glyphs: `→` `msg.sent`, `←` `msg.received`, `⇢` `reply.sent`, `⇠` `reply.received`, `✗`
    `msg.failed` (text = detail), `+` `session.spawned`, `▶`/`■` `run.started`/`run.ended` (text =
    detail), `·` `run.text`, `⚙` `run.tool` (text = `tool: args`), `↳` `run.tool_result`.
  - Control frames print as `-- dropped <n> events --`, `-- gap: older events no longer held --`
    and `-- daemon restarted --`.
  - Newlines in text print as `↵`. Text is cut to the terminal width unless `--full`, which removes
    only that cut (events are already capped at 4 KiB).
  - Consecutive `run.text` events with the same `(session_id, msg_id)` and no other event from that
    run between them are joined into one line. The line is printed at the run's next event, or after
    1 s without one.
  - `--json` prints every frame raw, one per line.
- `watch` connection handling:
  - Connect or socket errors: `watch` says so and retries every 2 s until Ctrl-C.
  - On each reconnect it resends its filters with `after_seq` = its watermark, and `boot_id` from
    the last hello. The watermark is the highest `seq` such that every event received up to that
    `seq` has been printed. Buffered `run.text` waiting to be joined holds it back. Backfill events
    at or below a `seq` already printed are skipped. A changed `boot_id` prints
    `-- daemon restarted --`.
  - `--no-backfill` applies only to the first connect.
  - An error response (bad `--session`) exits 1 and is not retried.
- `attach <session>` resolves the session (§5, this device). It exits 1 with the reason if the
  session:
  - isn't found or is ambiguous;
  - isn't `starting`, `idle` or `busy`;
  - has no `tmux_socket`/`tmux_pane`;
  - has a pane that no longer exists (`tmux -S <socket> display -p -t <pane>`).

  If a message is in flight, it first prints `in flight: <msg_id> from <sender>; typing now takes over
  that turn (R9)`. The `sessions` response includes `in_flight` and its sender for this. It needs a
  TTY. Outside tmux, it `exec`s `tmux -S <tmux_socket> attach -t <tmux_pane>`. Inside a
  tmux client on the same server, it runs `switch-client -t <tmux_pane>`. Inside a different tmux
  server, it prints the outside-tmux command and exits 1. It works for any session with a recorded
  pane, not just visible spawns.

- The CLI sends as the device's **`cli` pseudo-session** (address `machine/cli`, never deliverable,
  name reserved). Run inside an agent session (hooks resolve, §6.5), it sends as that session instead.
- Without `--wait`, `send` prints the message id once it is `sent` (or `at_device` locally) and exits
  0; with `--wait` it waits for a terminal status. (The CLI defaults to not waiting because it is
  usually used from scripts; the MCP tool defaults to waiting because agents usually want the answer.)
- `--timeout` is a Go duration (default `30m`). On timeout: prints the id, exit code 3; the message
  continues. Exit 0 = replied/delivered, 1 = failed/expired (reason on stderr), 2 = usage error.
- `inbox` shows waiting messages for a session (default: the current one) without delivering them.

### 8.4 Agent interface: MCP or CLI (D26–D28)

**Agent interface** (glossary): how an agent session calls intercom, through MCP tools (`mcp`) or
through `intercom agent …` shell commands (`cli`). Unrelated to the `Transport` interface (§3).

- **Scope.** `cli` is supported for `claude`. `codex` stays `mcp` because its sandbox blocks the daemon
  socket (S9). `gemini` and `opencode` stay `mcp`: neither
  has a known skill location to teach the commands, and OpenCode also reads `~/.claude/skills`.
  Deferred, trigger: a skill location for that agent. `intercom interface cli gemini` exits 2 with
  that reason.
- **Setting.** `interface` in `config.toml` maps an agent to `mcp` or `cli`, for example
  `interface = { codex = "cli" }`. An agent that isn't listed is `mcp`. Commands:
  `intercom interface` (show), `intercom interface cli|mcp [claude|codex …]` (no agent = both). A
  plain `setup` applies the stored value for each agent. `setup --interface cli|mcp` overwrites the
  stored value for every agent it configures, then applies it. The daemon re-reads `config.toml` when
  its mtime changes, as it does for `policy.toml` (§10.2).
- **Agent namespace (D27).** `intercom agent <command>` is the whole agent-facing CLI. These are
  the same commands and semantics as the MCP tools:

  | Command | MCP tool |
  |---|---|
  | `sessions` | `list_sessions` |
  | `send <to> <prompt\|->` | `send` |
  | `await <id>` | `await` |
  | `reply <text\|-> [--id ID]` | `reply` |
  | `inbox` | `peek_inbox`, own session only |
  | `name <new>` | `set_name` |
  | `whoami` | `whoami` |

  - **Output.** Every `agent` command prints JSON: on success, exactly the MCP tool's result object.
    On failure it prints `{"error":{"code":…,"message":…}}`.
  - **Exit codes.** 0 = success and done. 3 = not done yet (`done: false`). 1 = failure. 2 = usage.
    4 = the calling session can't be resolved.
  - **Flags.** `send` takes `--no-reply`, `--wait-s N` (default 50, clamped to 1–600),
    `--no-wait`, and `--spawn-agent/--spawn-cwd/--visible/--spawn-model`. It sends with
    `wait: true` unless `--no-wait`, so `would_deadlock` (§7.7) applies as for MCP. `await <id>` takes
    `--wait-s N` (same default and clamp).
  - **Caller.** It is resolved in §6.5 order: step 0 (`INTERCOM_SPAWN`), then `INTERCOM_SESSION_ID`,
    then `CLAUDE_CODE_SESSION_ID`, then the process walk. The walk uses the agent named by
    `--agent claude|codex`, which every command in the CLI skill passes, and stops at the first
    process whose basename is exactly that agent, so helper binaries such as `codex-linux-sandbox`
    don't count. If several live sessions share that pid, or none matches, the command exits 4. It
    never falls back to the `cli` pseudo-session.
  - **Existing commands.** Plain `intercom send`, `sessions --json` and the rest are unchanged.
    They stay the human and script interface, with today's caller rules.
- **Shell permission.** Agents in safe modes (spawns run with D23 flags) can only run commands that
  are pre-approved.
  - **Claude.** `setup` adds exactly `Bash(intercom agent:*)` to `permissions.allow` in
    `~/.claude/settings.json`. It records in `config.toml` (`owned_rules`) that it added the rule, and
    removes it on switching to `mcp` only if `owned_rules` says intercom added it. A rule the user
    added themselves is never removed. S9 checks that `dontAsk`, headless `default` and visible spawns
    honour the rule, and that compound commands (`;`, `&&`, `$(…)`, pipes) are not approved by it.
    Both hold (docs/spikes.md).
  - **Codex.** Codex has no allow rule. Its sandbox decides, and it says no: in S9, `connect` to the
    daemon socket failed with `operation not permitted` for headless spawn, headless resume and visible
    spawn (`-a never`), with both `-s read-only` and `-s workspace-write`. So Codex stays `mcp`, and
    `intercom interface cli codex` exits 2 with that reason. Trigger to revisit: a Codex setting that
    allows one Unix socket in both safe modes.
- **PATH.** `setup` installs `~/.local/bin/intercom` as a symlink to its own binary, and the
  daemon's `pathEnv()` includes `~/.local/bin`. The skill's commands start with `intercom agent`, so
  the Claude rule matches. S9 checks that the command resolves in spawned and interactive shells.
- **Switching** runs the same per-agent steps as `setup`, idempotently.
  - **To `cli`:**
    - Remove intercom's MCP registration: for Claude, `claude mcp remove --scope user intercom`; for
      Codex, drop `[mcp_servers.intercom]` and its tool approvals from the managed block, keeping the
      hooks.
    - Remove the `ic-claude` launcher, which loads `server:intercom` channels (D28), and print how to
      start Claude now.
    - Install the CLI skill variant and the Claude permission rule.
  - **To `mcp`:** the reverse, including reinstalling `ic-claude`.
  - Hooks, the daemon and policy are untouched either way.
  - Sessions that are already open keep the MCP server or tool list they started with until they
    restart. Their skill and permission rule can change underneath them. `intercom interface` prints
    a note to restart open sessions.
- **Message wrapper.** The receiving daemon chooses the §7.8 footer by the target agent's interface.
  For `mcp` it is unchanged. For `cli` it says: `Reply with intercom agent reply (it reads stdin), or
  end your turn and your final message is sent back automatically.`
- **Skill.** `skill/SKILL.md` stays the MCP variant. `skill/SKILL-cli.md` has the same rules, with
  commands instead of tools. Its waiting pattern: `intercom agent send … --wait-s 540`, then
  `intercom agent await <id> --wait-s 540` while the exit code is 3. It tells the agent to give its
  shell call a timeout above 540 s (Claude Bash: `timeout` 600000 ms).
  If Codex CLI mode is ever enabled, measure its shell timeout first and wait at most that minus 10 s.
  - Claude's skill is written to `~/.claude/skills/intercom/`. Codex's skill is written to
    `${CODEX_HOME:-$HOME/.codex}/skills/intercom/` (O7).
- **Doctor** shows each agent's interface. For `cli` agents it checks the skill, the Claude rule, the
  `~/.local/bin/intercom` link, and that `ic-claude` is gone, and warns that idle Claude push is off
  (D28). For `mcp` agents it keeps today's checks.
- **Out of scope:** a lazily started MCP server, or one shared MCP server per machine. Agents start
  MCP servers per session and give no way to defer that. Trigger: an agent that supports on-demand or
  shared MCP servers.


### 8.5 Ask and switch (D29–D32)

**`intercom ask <target> [--new] [--timeout DUR] [--json] <prompt|->`**
- **Targets.**
  - `claude`: agent `claude`.
  - `codex`: agent `codex`.
  - `google`: agent `agy`, D31.
  - `glm`: agent `codex` with `model: "glm"`, D25.

  An unknown target exits 2 with the list of targets.
- **Socket op.** `ask` is its own socket operation (`OpAsk`), not a `send` with `spawn`. Only this op
  skips `spawn_roots` (D30). A plain `send --spawn-agent` or an MCP `send` with `spawn` keeps every
  check. An ask never builds an envelope for the hub: target sessions are on this machine.
- **Caller.** The CLI resolves it in §6.5 order:
  1. `INTERCOM_SPAWN` (step 0).
  2. `INTERCOM_SESSION_ID`.
  3. `CLAUDE_CODE_SESSION_ID`.
  4. The agent process walk, stopping only at a process whose basename is exactly an agent name.

  If the walk finds an agent process but no live session for it, the ask exits 4. Only a shell with
  no agent process above it is the plain-terminal caller `cli`.
- **Folder.**
  - A session caller's ask runs in that session's recorded `cwd`. The daemon uses its own record,
    not a path from the client.
  - The `cli` caller's ask runs in the CLI's current folder, sent with the op. This is the user's
    own terminal, on the same trust footing as running the agent there by hand.
- **Thread.**
  - **Key.** It is (caller, target, folder). A caller that moves to another folder gets a new thread
    there. The daemon stores threads in a `threads` table with a unique key: caller, target, folder,
    session id, created, last used.
  - **Write.** The row is written when the ask registers the spawned session (§7.9), in the same
    transaction. If the spawn fails, the row is deleted.
  - **Races.** Asks with the same key are serialized by the daemon, so two racing asks can't both
    spawn.
  - **Re-key.** When the target session is re-keyed (`pending-…` → real id, §6.3), the row follows.
  - **End.** The thread is dropped when its target session is forgotten, or when it hasn't been used
    for 14 days. A caller that starts a new conversation (Claude `/clear`) has a new session id, so
    it starts new threads. The old ones expire.
  - **No memory.** If policy `resume_dormant = false`, the target is forgotten after each run, so
    there is no memory. `ask` prints `(no memory: resume_dormant is off)` on stderr each time and
    still answers.
  - `--new` drops the thread before asking.
- **Run.**
  - With no thread, the daemon spawns a headless session of the target's agent in the folder.
  - With a thread, it sends the prompt to that session, normally a headless resume (§7.9).
  - The prompt goes in the §7.8 wrapper. `ask` waits for the reply, up to `--timeout` (default 10
    minutes).
- **Replies to asks are never delivered into the caller session** (the §7.5 delivery table does
  not apply). They are stored for `intercom status` and `intercom await` only. This includes a
  reply that arrives after the ask timed out. The outbound message row is marked `ask`.
- **Output.**
  - It prints the reply text with the `[auto-reply: …]` line removed, and exits 0.
  - On failure it prints `<target> failed: <reason>` on stderr and exits 1.
  - On timeout it prints `<target> is still working (id <msg>); run intercom await <msg>` and exits
    3.
  - Exits 2 for usage errors and 4 for an unresolved agent caller.
  - `--json` prints `{target, reply, id, session}`.
- **Policy (D30).** `receive = false`, `deny.cwd` and `deny.names` refuse it with
  `rejected_by_policy`. `max_headless` applies, and if it is full the ask waits.
- **Watch.** An ask is an ordinary message, so `intercom watch` shows it. Run events appear for
  Claude, Codex and `agy`.

**`agy` agent profile (D31)**
- **Spawn:** `agy -p "<wrapped>" --output-format stream-json <perm>`.
- **Resume:** the same command plus `--conversation <id>`.
- **Session id:** learned from `conversation_id` in the first output line. The session is `pending-…` until
  then (§6.3 re-key).
- **Reply:** the `response` field of the `result` line. `status != "SUCCESS"`, an `error` field or a non-zero exit gives
  no text.
- **Permission mapping:**

  | Mode | Flags |
  |---|---|
  | `default` | `--mode plan`. S10: with no mode, headless `agy` runs tools freely; plan mode is read-only. A request plan mode can't carry out gets an empty reply, which fails as `turn_ended_without_reply` |
  | `edits` | `--mode accept-edits` |
  | `bypass` | `--dangerously-skip-permissions` |

- **Profile fields:** `streams`, `stopHook`, no `visibleSpawn`, no `promptHook`.
- **Hooks** (`~/.gemini/config/hooks.json`, set `intercom`), as measured in S8:

  | agy hook | Becomes | Notes |
  |---|---|---|
  | `SessionStart` | `SessionStart` | |
  | `PreInvocation` | `UserPromptSubmit` | only `invocationNum` 0; it fires for every model call |
  | `Stop`, `fullyIdle` true | `Stop` | the final text is read from `transcriptPath`: the last `PLANNER_RESPONSE` since the last `USER_INPUT` |
  | `Stop`, `fullyIdle` false | a pause | a background command still runs; agy goes on by itself, starting again at `invocationNum` 0, in the same turn |

  Hooks whose `conversationId` isn't `rootConversationId` come from subagents and are ignored. There is no
  session-end hook: the daemon sees that the process is gone (§6.6). The process is named `antigravity`.
- **Interrupt.** Esc fires no hook, so the session stays `busy` until its next turn ends.
- **No visible spawn.** Interactive `agy` asks before commands in `plan` and `accept-edits`, so only `bypass` would
  meet D23. It also opens with a setup wizard and a trust dialog on first use.
- **Local only.** `agy` sessions are never synced to the hub (they're excluded from `SyncSessions`),
  and `agy` is not a `spawn.agent` value on the wire, so the hub, D16 and the schema don't change.
  Remote machines can't message them. Asks are local.
- **Wrapper footer.** For agents without intercom tools (`agy`), the §7.8 footer says
  `End your turn; your final message is sent back automatically.`
- **`edits`:** S10 (6a) checks that `--mode accept-edits` edits without prompting.

**`/switch` (D32)**
- **Setting.** It is a per-session field, `switch_to` (a target, or empty).
  - `intercom switch <target>` sets it.
  - `intercom switch back`, or naming the target that matches the session's own agent with no model
    (a Claude session's `claude`, a plain Codex session's `codex`), clears it. To ask a separate
    Claude from a Claude session, use `intercom ask claude`.
  - `intercom switch` alone shows it.
  - `intercom switch <target> <prompt…>` runs one `ask` without changing it.

  These need a calling session (exit 4 without one).
- **Which sessions can switch.** Only sessions whose agent profile has `promptHook`: a
  `UserPromptSubmit` hook that can return `additionalContext`. That is Claude, which S10 confirmed.
  Codex gets it only if S10 (6d) confirms it. For any other agent, `intercom switch` exits 2 with the
  reason.
- **Hook.** intercom's `UserPromptSubmit` hook acts when the session has `switch_to`, except when:
  - the prompt starts with `/switch` (slash commands handle it);
  - the prompt starts with `<intercom-message` (an intercom delivery, §7.8);
  - a message is in flight with `in_flight_turn_started` false (our own hand-over).

  Otherwise:
  - It reports the turn start to the daemon first, as today.
  - It runs the ask synchronously, with a timeout of 840 s, on the same thread as
    `intercom ask <switch_to>`, so `/switch` and `ask` share memory.
  - It prints
    `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":…}}`. The context
    says: the user is talking to `<target>`; the message was sent to it; print the reply below
    verbatim, starting with `<target>:`, and do nothing else.
  - If the ask fails, the context says to print `<target> failed: <reason>`. If it timed out, it
    says to print `<target> is still working (id …); /switch <target> "status" or intercom await …`.
  - This is the one exception to §6.2's "prints nothing, gives up after 2 s".
  - `setup` gives intercom's Claude `UserPromptSubmit` hook a `timeout` of 900 s (and Codex's, if
    it gets `promptHook`). Every other hook keeps its short timeout.
- **Slash command.**
  - `setup` installs `~/.claude/commands/switch.md`. It runs `intercom switch $ARGUMENTS` with a Bash
    `timeout` of 600000 ms and tells Claude to print its output verbatim. Its frontmatter allows
    `Bash(intercom switch:*)`.
  - S10 (6d) checks that `UserPromptSubmit` sees the typed `/switch …` text, so the hook can skip
    it.
  - Codex gets an equivalent only if S10 finds a Codex custom-command mechanism.
- **Plain language.** The skill gets a section: to ask another agent, run
  `intercom ask <target> "<prompt>"` (Bash `timeout` 600000 ms) and print the reply verbatim,
  prefixed `<target>:`. To switch, run `intercom switch <target>`. `setup` adds
  `Bash(intercom ask:*)` and `Bash(intercom switch:*)` to Claude's `permissions.allow`. It records them
  as intercom's own in `config.toml` (`owned_rules`) and never removes a rule the user added.
- **`intercom await <id> [--timeout DUR]`** is added to the plain CLI (§8.3). It waits for a message
  you sent and prints the reply, with the same exit codes as `ask`.

### 8.6 Switch hand-off (D33–D35)

- **History.** The `UserPromptSubmit` payload's `transcript_path` is the session's transcript. The
  daemon renders the part after the thread's `history_off` (a new column on `threads`; 0 for a new
  thread) as plain text:
  - `User: …` for typed user messages;
  - `Claude: …` for assistant text;
  - `Claude ran <tool>: <one-line input>` and `→ <output, first 400 chars>` for tool calls and
    results.

  Hook-injected context, system lines and intercom deliveries are skipped. The rendering is capped at
  60,000 characters, keeping the most recent part, with a first line `(earlier conversation omitted)`
  when cut. After a successful forward, `history_off` is set to the transcript's size at the time it
  was read. The forwarded prompt is:

  `This is a Claude Code session the user just handed to you (<target>). Here is the conversation so
  far (or: since your last turn):` + rendering + `The user's new message:` + the typed text.
- **Permission mode (D34).** The hook passes `permission_mode` from its payload. `ask` maps it for
  Codex as D34 says; `agy` maps `default`/`plan` → `--mode plan` with read-only commands,
  `acceptEdits` → `--mode accept-edits`, and `bypassPermissions` →
  `--dangerously-skip-permissions`. A mode it doesn't know → the policy default. The mode applies
  to that run only; the session record keeps no mode.
- **Activity (D35).** The daemon keeps the run events of the ask's headless run (§7.12, from the
  normalizer) and returns them with the reply: each `run.tool` as `$ <command>` or `<tool>: <args>`,
  at most 40 lines, then the reply. The hook context tells the agent to print the activity block and
  the reply verbatim, starting with `<target>:`.
- **Footer.** Messages sent by `ask` and `/switch` end with `Answer the user directly; your final
  message is shown to them.` and never mention the `reply` tool (§7.8). The reply tool fails inside
  headless runs, which was seen live.
- **Scope.** This covers Codex, GLM (Codex on GLM) and Google (`agy`). A `/switch claude` from a
  Codex session waits for Codex `/switch` support (§8.5).


## 9. Hub

### 9.1 HTTP endpoints

| Endpoint | Auth | Purpose |
|---|---|---|
| `GET /v1/auth/config` | none | returns `{github_client_id, min_client_version}` |
| `POST /v1/auth/exchange` | GitHub access token from device flow | verifies via GitHub `GET /user`, checks allowlist, registers/reuses device, returns device token; GitHub token is discarded |
| `GET /v1/connect` | device token (Bearer) | WebSocket upgrade, routed to the user's `UserHub` |
| `GET /v1/devices`, `DELETE /v1/devices/<machine>` | device token | list / revoke |
| `GET /v1/healthz` | none | liveness |

### 9.2 WebSocket frames

All frames: `{"t": <type>, …}`. Types: `hello` (daemon → hub: protocol version, client version,
device_id), `welcome` (hub → daemon: user_id, login, machine) or `error` then close; `sessions_sync`
(daemon → hub: full snapshot of this device's non-forgotten sessions on connect, then deltas
`{upsert|remove}`); `sessions_query` (daemon → hub) answered by `sessions_view` (all of the user's
sessions with `device_online`); `envelope` (either direction); `ack` (`{id}`; receiver → hub after
durable commit; hub → sender meaning "stored", repeated for duplicates); `status`
(`{id, status, failure?, spawned_address?}`, either direction, routed to the sender's device);
`error` (`{code, message, id?}`); `revoked` (hub → daemon, then close).

Keepalive: the daemon sends `ping` every 30 s, answered by the hub's WebSocket auto-response without
waking the DO. Presence is computed when needed from each socket's last auto-response timestamp: a
device is online if its socket is open and pinged within 90 s. When the hub is unreachable,
`list_sessions` returns this device's sessions plus `hub_unreachable: true`.

A `hello` with a client version below `min_client_version` gets `error {code: "outdated"}`; the daemon
stops reconnecting, marks itself `outdated` (shown by `doctor`), and keeps routing locally.

### 9.3 Routing in `UserHub`

On `envelope` from a device:
1. Dedup by `id` (seen ids kept 7 days with the metadata); a duplicate is re-acked and otherwise ignored.
2. Overwrite `from.*` (§7.1); resolve `to.login` via `Directory`; if it is a different user →
   `status failed rejected_cross_user` to the sender (the v1 check is the function
   `authorizeRecipient()`; v2 replaces its body).
3. Resolve `to.machine` to a device; unknown → `no_such_session`. For `kind: prompt` without `spawn`,
   resolve the session against that device's last `sessions_sync` (by `to.session_id` if set, else
   name or `@ref`); unknown → `no_such_session`. If the target device is offline, the last synced
   list is used. Replies (`kind: reply`) and spawn requests skip session resolution; the device
   resolves them.
4. Enforce the per-user rate limit and size limit.
5. Set `expires_at` = now + `ttl_s`; store in SQLite; `ack` the sender; set an alarm for the earliest
   expiry; forward to the target device if online.
6. On the target's `ack`: delete the body, keep metadata, send `status at_device` to the sender.
7. `status` frames addressed to an offline device are stored (with the metadata) and replayed on its
   reconnect, like envelopes. On reconnect of a device, forward its stored status frames and envelopes
   in the order they were stored.
8. Alarm: expire stored messages past `expires_at` (`status expired` to sender), purge metadata older
   than 7 days.
All presence and rate counters live in SQLite or WebSocket attachments, since in-memory state is lost
when the DO hibernates.

### 9.4 Revocation

`DELETE /v1/devices/<machine>` (from any of the user's devices) deletes the device's token hash, sends
`revoked` and closes its socket, frees its machine name, and fails its stored messages with
`device_revoked`. A daemon that receives `revoked` or a 401 on connect stops reconnecting, marks itself
`signed_out` (shown by `doctor` and `sessions`), deletes its token, and keeps routing locally.

## 10. Security

### 10.1 Model

v1 trusts: the local user account, the hub operator, and GitHub's identity. It defends against:
other users (D10), hub routing bugs (D9), runaway agent loops (§7.7), and other local users (0700/0600
files).

### 10.2 Local policy (`~/.intercom/policy.toml`)

```toml
receive = true                    # master switch for inbound delivery on this device
resume_dormant = true             # allow headless resume of dormant sessions
spawn_roots = []                  # dirs where spawn may start sessions
headless_permission_mode = "default"
headless_timeout = "30m"
max_headless = 2
max_visible = 4                   # live visible sessions per device (§7.9); over it → rejected_by_policy
turn_timeout = "30m"
[deny]
cwd = ["~/finance/**"]            # sessions whose cwd matches never receive (primary control)
names = []                        # name globs; secondary, since names can change
```

- Checked by the receiving daemon **when a message is accepted** (before ack) and **again at
  delivery**. Checks: for envelopes that arrived over the transport, `from.user_id` equals this
  device's `user_id` (D10; locally routed envelopes never left the device and skip this check, which
  also covers messages created before first sign-in with `user_id: 0`); `receive`; `deny.cwd`
  against the session's `realpath(cwd)`; `deny.names`; for spawn, `spawn_roots`.
- The file is re-read when its mtime changes (checked at each use). Missing file = the defaults above.
  A file that fails to parse = `receive = false` (fail closed), logged, and reported by `doctor`.
- Rejections → `rejected_by_policy` to the sender (ack the hub first so it isn't redelivered).

### 10.3 What D9 does and doesn't protect

It stops a hub bug from reaching a session local policy excludes, or delivering another user's
message. It does **not** stop a compromised hub from impersonating *you*: in v1 the hub vouches for
`from.user_id`, so whoever controls the hub can inject prompts into any session your policy allows,
including headless resumes and headless spawns, and sessions often run with broad permissions. (Visible spawns can't come over the hub, D24.) That is code execution on
your machines. This is accepted risk **R1**, and the README states it in plain words next to the
default hub URL. v2 device signing (§13) removes it.

### 10.4 Sign-in and tokens

- `intercom login`: `GET /v1/auth/config` → run the GitHub device flow directly against GitHub with
  the public `client_id` (no scopes) → `POST /v1/auth/exchange` with the GitHub token and the chosen
  machine name (and the old `device_id` if `config.toml` has one) → hub verifies the user, applies the
  allowlist, enforces unique machine names, issues the device token. Re-login with an existing
  `device_id` replaces that device's token instead of creating a second device.
- No client secret is needed (device flow); the self-host OAuth App only needs device flow enabled.
- Token format `ic1.<user_id>.<device_id>.<32 random bytes, base64url>`; the hub stores SHA-256 of the
  secret part in the user's `UserHub`. The `user_id` prefix routes the request to the right DO; the DO
  verifies the hash. Tokens don't expire; revocation is the control.
- **Allowlist** (hub secret `ALLOWED_GITHUB_IDS`, comma-separated numeric ids; unset = open sign-up; a secret so redeploys can't reset it) is
  checked at exchange **and on every `/v1/connect`**, so removing an id cuts off all its devices at
  their next connection. Changing the variable redeploys the Worker, which drops current sockets, so in
  practice the cut-off is immediate.
- Re-login with a `device_id` the hub no longer knows (e.g. after revoke) creates a new device.

### 10.5 Data held by the hub

The hub sees message bodies in plaintext while it stores them (until ack or expiry, D14) and routing
metadata for 7 days. The README says so and recommends self-hosting for sensitive work.

## 11. Accepted risks

| # | Risk | Compensating controls | Ends when |
|---|---|---|---|
| R1 | Compromised hub can inject prompts into your sessions (§10.3) | Self-host; small hub code; policy `receive`/`deny`/`resume_dormant`; headless permission mode; README disclosure | v2 device signing with out-of-band pairing |
| R2 | Auto-reply may contain an answer meant for a human who typed into the same session at the same moment | One in-flight message; skill tells agents to use explicit `reply` | Inherent; documented |
| R3 | Hub sees plaintext bodies (§10.5) | Delete on ack; TTL; metadata-only log | End-to-end encryption (post-v2) |
| R4 | Claude channels, `codex queue`, Codex hooks are new and may change | Adapter selection per message; `tmux` and `stop-hook` fallbacks; `doctor` checks agent versions | — |
| R5 | `tmux` hand-over types into a pane; if the agent shows a modal (e.g. a permission prompt) while `idle`, the paste lands in it | `tmux` is last among push adapters; only used when hooks report `idle` | — |
| R6 | `stop-hook` may deliver a message twice if the hook printed it but its confirmation was lost | 10 s lease; the wrapper carries the message id, and the skill tells agents to ignore an id they have already handled | — |
| R7 | A visible session runs with D23 flags in a tmux server that anyone with the user's account can attach to. With `bypass` it acts without asking, and it runs until it exits or is forgotten | Same-device only (D24); `spawn_roots` (default empty = off); `max_visible`; non-prompting flags; failed spawns are killed (§7.9 step 4); `forget` kills it; README disclosure | — |
| R8 | Agents change their stream output formats (D20). `run.*` events can then disappear without warning | The reply extractor is separate and fails loudly (no result → `turn_ended_without_reply`); the drop counter is logged; there are fixture tests per agent | — |
| R9 | A human typing or pressing Esc in an attached pane while a message is in flight takes over that turn. The sender's message can then end with a reply meant for the human (as R2), `turn_ended_without_reply` or `turn_timeout` | The skill and README say to wait for the reply before typing; `attach` prints the in-flight message id first | Inherent; documented |

## 12. Install and setup

- **Repo layout:** `cmd/intercom/` (main), `internal/{daemon,sockapi,store,adapters,hooks,mcp,policy,
  transport,cli}`, `hub/` (Worker, `wrangler.toml`), `protocol/` (schema + fixtures), `skill/SKILL.md`
  (embedded into the binary with `go:embed`), `docs/`, `spikes/`, `test/e2e/`. Module path
  `github.com/nolanmak/IntercomMCP`.
- **Distribution:** goreleaser → GitHub Releases (darwin/linux × amd64/arm64) and a Homebrew cask in
  `nolanmak/homebrew-tap` (opened as a PR; skipped until the `HOMEBREW_TAP_GITHUB_TOKEN` secret exists); `go install github.com/nolanmak/IntercomMCP/cmd/intercom@latest`. The default
  hub URL is a source constant (so `go install` builds get it too).
- **`intercom setup`** (idempotent; prints each change; `--dry-run`):
  1. `login` if not signed in (skippable with `--local` for single-device use).
  2. Install and start the daemon service (§6.1).
  3. Claude: add the hooks of §6.4 to `~/.claude/settings.json` and register `intercom mcp` as a
     user-scope MCP server (`claude mcp add --scope user`). Codex: hooks and `[mcp_servers.intercom]` in
     `~/.codex/config.toml` inside a marked managed block (with `tool_timeout_sec = 660` and
     `[mcp_servers.intercom.tools.<tool>] approval_mode = "approve"` for each tool, so Codex doesn't ask
     before every call), then tells the user to start Codex once
     and choose "Trust all" for the new hooks (S3). intercom's hook entries are recognised by the command
     prefix `intercom hook`; other hooks are preserved.
  4. Install the launcher `~/.local/bin/ic-claude`, which runs
     `claude --dangerously-load-development-channels server:intercom "$@"` (S1; the user confirms a
     one-time warning). Plain `claude` is not wrapped; Claude sessions started without it still work
     via `stop-hook`/`tmux`/resume, just without idle push. Codex needs no launcher (S2).
  5. Write the embedded skill to `~/.claude/skills/intercom/SKILL.md` and to
     `${CODEX_HOME:-$HOME/.codex}/skills/intercom/SKILL.md`. Overwrites only files containing intercom's marker line.
- **`intercom doctor`**: daemon running (and linger on Linux), hub reachable, signed in, hooks and MCP
  present for each installed agent, agent versions, launchers present, policy parses, adapters
  available per live session. v0.7 adds:
  - `tmux` ≥ 3.2 on PATH; otherwise a warning: "visible spawn unavailable".
  - `spawn_roots` empty; an info line: "spawning disabled".
  - Each `spawn_roots` entry not trusted in Claude (`~/.claude.json`, read-only): a warning, "visible
    Claude spawns there will show a trust dialog".
  - `max_visible` is an integer ≥ 1, shown with the current visible count.
  - Which agents passed S6/S7 for streaming and visible spawn.

  None of these fail `doctor`.
- **Self-host:** `cd hub && npm ci && npx wrangler deploy`, after creating a GitHub OAuth App with
  device flow enabled and setting `GITHUB_CLIENT_ID` (and optionally `ALLOWED_GITHUB_IDS`). See
  `docs/self-host.md`.

## 13. v2 (designed-for, not built)

Cross-user messaging (friends, the Ship Systems org), contacts, shared sessions, the `trust` label for
outside senders, an approval gate, and device signing. v1 keeps these seams so v2 doesn't break v1
fields: user ids in addresses and envelopes; the envelope `v` field; the reserved `trust` attribute;
recipient authorisation isolated in `authorizeRecipient()`; delivery into a user's devices isolated in
`deliverToUser(userId, envelope)`, which v1 only calls for the sender's own `UserHub`; a sectioned
policy file. v2 is still real work, not a config flip: DO-to-DO forwarding between users' `UserHub`s,
new fields (device public keys, an optional envelope signature, an approval status) and tables. It gets
its own spec amendment before any of it is built.

## 14. Build order

Do not start a stage before the previous exit passes.

**Stage 0 — Spikes.** Each has a script in `spikes/` and a result in `docs/spikes.md`; the sections
named are updated before Stage 1.
- **S1** Claude channel: a self-built MCP server pushes into an *idle* interactive session; launch flags,
  login/allowlisting requirements; whether the pushed turn fires `UserPromptSubmit` and `Stop`.
  → §6.4, §7.3, §12 step 4.
- **S2** Codex: does `codex queue` reach a normally launched interactive TUI, and what launcher setup is
  needed; idle-only or mid-turn; how to learn the thread id from inside the session; do queued turns
  fire hooks; headless `exec resume`/`exec` flags, final-message capture, new thread id. → §6.3,
  §6.4, §7.3, §7.9, §12 step 4.
- **S3** Codex hooks: event names, payloads, turn-end text; if none, the transcript-watching fallback.
  → §6.4, §7.4, §7.5, §12 step 3.
- **S4** Session-id discovery in hook and MCP child processes for both agents (env vs process tree),
  for native, npm and Homebrew installs. → §6.5.
- **S5** Claude resume and turn ends: `claude -p --resume` keeps the `session_id`; hooks fire in `-p`
  runs (and `INTERCOM_RUN` suppression works); `/clear` and `StopFailure` payloads; whether `Stop` fires
  on Esc interrupt, and the transcript markers for an interrupt and a completed turn; the
  `headless_permission_mode` mapping for Claude. → §6.4, §7.4, §7.9.
- S1 and S2 also measure each agent's MCP tool-call timeout (→ `max_wait_s`, §8.1).
- Exit: all five written up. If S1 fails, Claude idle push is dropped (Claude uses `stop-hook`/`tmux`)
  and D11/§7.3/§12 are amended. If S2 fails, same for Codex with `tmux`. If S3 finds neither hooks nor a
  transcript marker, Codex replies are explicit-only and §7.5 is amended.

**Stage 1 — Single device.** Daemon, socket API, store, sessions, hooks, MCP server, CLI, all adapters,
local routing, replies, waits, limits, policy, plus `setup --local`.
- Exit: `test/e2e/local.sh` passes. It assumes Claude Code and Codex are installed and logged in and
  tmux is available; it starts one Claude and one Codex session in tmux via the launchers; prompts ask
  the receiver to reply with a random nonce, and assertions check status transitions and that the reply
  contains the nonce. Cases: Claude→Codex and Codex→Claude with `wait`; delivery to a dormant session
  by resume; a `spawn` round-trip; a `deny.cwd` session fails with `rejected_by_policy`; daemon restart
  mid-flight recovers per §6.6.

**Stage 2 — Hub.** Worker, DOs, auth endpoints, WebSocket frames, routing, store, alarms, revocation,
allowlist; protocol schema, generated TS types and fixtures in CI for both languages (D16).
- Exit: hub tests run in CI under `wrangler dev`/Vitest pool workers, including forced DO eviction
  between steps; manual Air → Legion round-trip; a message sent while Legion's daemon is stopped is
  delivered after restart; duplicate send of the same id is processed once; a revoked device is
  disconnected and can't reconnect; a cross-user send fails with `rejected_cross_user`.

**Stage 3 — Packaging.** `setup`, `doctor`, service units, goreleaser, tap, SKILL.md, README (with the
R1/R3 disclosure), `docs/self-host.md`.
- Exit: on a clean macOS user account and a clean Linux box with Claude Code and Codex already logged
  in, the release binary + `intercom setup` + `test/e2e/local.sh` pass with no manual config edits.

**Stage 7 — Switch hand-off (v0.10).**
- **7a — Hand-off.** History rendering, `history_off`, the permission mode, the activity block and the
  footer.

  Exit: unit tests for rendering a recorded Claude transcript (skips, cap, tool lines), that only the
  delta is sent on the second forward, the mode mapping for each Claude mode, the activity lines from
  a recorded Codex run, and the footer. A live Claude session in a hidden tmux pane (`--permission-mode
  bypassPermissions`):
  - Claude does some work, then `/switch codex`, then the user types `continue`. Codex's answer shows
    it knows the task.
  - A request to edit a file shows `$ …` activity and the edit lands.
  - After `/switch back`, Claude knows what Codex did.

**Stage 6 — Ask and switch (v0.9).** Do not start a step before the previous step's exit passes.
- **6a — Spike S10.** These results are recorded in `docs/spikes.md`.
  - Already shown: a Claude `UserPromptSubmit` hook's `additionalContext` makes Claude print the reply
    as its answer and clears the input. A blocking hook puts the prompt back. `agy -p --conversation`
    resumes a conversation.
  - Also shown: headless `agy` with no mode runs tools freely, and `--mode plan` is read-only, so
    `default` maps to `--mode plan`.
  - Still to check (before 6b and 6d):
    - Does `--mode accept-edits` edit without prompting?
    - Does Claude's `UserPromptSubmit` receive the typed `/switch …` text?
    - Does a 900 s hook timeout hold?
    - Does Codex support `additionalContext`, and does it have custom commands?

  Exit: written up.
- **6b — The `agy` profile (D31).**

  Exit: unit tests for the spawn and resume commands, id learning, reply parsing and error handling
  against recorded `agy` output fixtures. A live spawn and resume through the daemon.
- **6c — `intercom ask` (D29, D30).** Threads, local policy, output and exit codes.

  Exit: unit tests that a first ask spawns and a second resumes the same session, that `--new` starts
  over, that `deny.cwd` refuses, that the reply is printed without the auto-reply line, and the
  timeout exit 3. A live ask to each of `claude`, `codex`, `google` and `glm`.
- **6d — `/switch` (D32).** The session field, `intercom switch`, the hook path, the hook timeout,
  the Claude slash command and permission rules, the skill section, and Codex as far as S10 allows.

  Exit: unit tests for the hook output (switch set, unset, a `/switch` prompt, a failed ask). A live
  Claude session in a hidden tmux pane: `/switch codex`, a plain message gets `codex: …` as the
  answer, a follow-up remembers, and `/switch back` returns to Claude.
- **6e — Docs.** README and skill.

**Stage 5 — Optional MCP (v0.8).** Shipped for Claude; Codex stays `mcp` (S9). Do not start a step before the previous step's exit passes.
- **5a — Spike S9 (Claude and Codex).** Script in `spikes/`, results in `docs/spikes.md`. It checks:
  - **Claude:** with `Bash(intercom agent:*)` allowed, `intercom agent whoami` and `send` run without
    a prompt in an interactive session, under headless `default`, and in a visible `dontAsk` spawn.
    Compound commands are not approved.
  - **Codex:** `intercom agent whoami` under each run kind listed in §8.4, reaching the socket or not.
    The Codex shell timeout. The Codex skills directory (O7).
  - **Both:** `intercom` resolves on PATH, and the process walk is correct with two concurrent
    sessions of the same agent.

  Exit: written up. §8.4's Codex outcome, the skill wait values and O7 are filled in.
- **5b — The agent namespace (D27).** `intercom agent …` with JSON output, exit codes and caller
  rules; `send` with `wait: true`.

  Exit: unit tests that each command's output equals its MCP tool's result, that `would_deadlock`
  fires for a CLI send, that an unresolved caller exits 4, and that a fake helper process is skipped
  by the walk.
- **5c — Interface setting.** `config.toml` `interface` and `owned_rules`, `intercom interface`,
  `setup` (stored value and `--interface`), the switch steps both ways, the Claude rule, the
  `~/.local/bin` link, the `ic-claude` removal, the CLI skill, the footer variant, and `doctor`.

  Exit: unit tests for each agent's switch (idempotent, leaves user config and user-added rules
  alone). `test/e2e/local.sh` passes with Claude in `cli` mode, and with Codex in `cli` mode if S9
  allowed it; otherwise the test asserts that `intercom interface cli codex` is refused.
- **5d — Docs.** README: the two modes, what `cli` mode gives up, and how to switch.

**Stage 4 — Watch and visible spawn (v0.7).** The Stage 0–3 exits passed with v0.6 except
O7 (the Codex skills directory), which was later recorded in S9. Within Stage 4, do not start a step
before the previous step's exit passes.

- **4a — Spikes S6 and S7.** These follow the Stage 0 conventions: a script in `spikes/` and a dated
  section in `docs/spikes.md`. Their results amend §6.5, §6.7, §7.9, §7.12, D20, D23, R8, O8, O9 and
  O10, in place.
  - **S6 (Gemini; needs a Google login).** Covers:
    - the `-o stream-json` event names, how the final result and errors appear, and parity with
      `-o json`;
    - whether `--session-id` and `-i` work for an interactive launch in tmux;
    - whether the hooks see `INTERCOM_SPAWN`;
    - non-prompting interactive approval flags for each mode;
    - trust dialogs in a fresh cwd.

    The result is pass, fail or not run.
  - **S7 (Claude and Codex).** Covers:
    - Claude `stream-json` parity with `json` for success, `is_error` and a permission denial: same
      reply text and same outcome (text or failure);
    - whether `--permission-mode default` is still accepted headless;
    - the exact §7.9 visible launch for each mode in tmux on `-L intercom`: whether `SessionStart`
      and the turn hooks fire, see `INTERCOM_SPAWN` and fall within the pane's process tree (for
      Codex, the app-server case of §6.4);
    - whether `dontAsk` and the D23 Codex flags never prompt;
    - which first-launch dialogs appear in a fresh cwd (workspace trust, bypass confirmation);
    - the time until `SessionStart`.
  - **Exit:** S7 is written up and S6 is written up as pass, fail or not run. An agent that didn't
    pass keeps its v0.6 output format, gets no `run.*` events, and is refused visible spawn. That
    doesn't block 4b–4e.
- **4b — Streaming headless runs and the protocol change.** D20 for each agent that passed.
  `protocol/schema.json` `Spawn` gains `gemini` and `opencode` in the `agent` enum, and an optional
  `visible` boolean (absent = false; no valid fixture contains `"visible": false`). Go
  `protocol.Spawn` gains `Visible bool` (`omitempty`). The hub's hand-written spawn type in
  `userhub.ts` is replaced by the generated type. The daemon's spawn agent check
  (`internal/daemon/messaging.go`) accepts all four. Update the MCP and CLI `spawn` descriptions.
  - **Exit:** both suites pass valid, invalid and extra-fields fixtures for the new spawn shapes
    (D16). For each streaming agent, recorded fixtures give the same reply text and the same outcome
    as v0.6. `test/e2e/local.sh` passes.
- **4c — Ring and `watch`** (§6.2, §7.12, §8.3).
  - **Exit:** unit tests cover:
    - each kind's emit point and the headless-spawn order;
    - each normalizer;
    - filters, including following a re-key;
    - `watch.hello`, `boot_id` restart detection, `after_seq`, `watch.gap` and `watch.dropped`;
    - backfill bypassing the buffer.

    A case added to `test/e2e/local.sh` does a local headless Claude spawn while
    `intercom watch --json` runs, and checks the §7.12 order.
- **4d — Visible spawn and `attach`** (§6.3 `starting`, §6.5 step 0, §7.9, D21, D23, D24).
  - **Exit:** unit tests cover:
    - join by token and by pane pid;
    - `SessionStart` not resetting the slot;
    - a re-key collision;
    - deadline expiry, including across a daemon restart;
    - the D24 refusals;
    - the `max_visible` refusal;
    - rebinds on `/clear`;
    - the `forget` order.

    A new `test/e2e/visible.sh` covers each agent that passed its spike, and skips an agent that
    isn't installed. Each covered agent does a visible spawn, gets its reply, receives a second
    message through the normal adapters, and is cleaned up by `forget` (no tmux session left).
    There is also a case where the agent never registers, which checks that the `spawn_failed`
    detail carries pane text and the tmux session is gone.
- **4e — Skill, README and `doctor`.**
  - The skill adds when to choose a visible or a headless spawn, and the review pattern: send to
    several sessions with `wait: false`, then `await` each. `wait: false` sends are not tracked by
    `would_deadlock`, so a reviewer must answer with `reply` and never send back to the requester. On
    `rate_limited`, back off.
  - Telling the human about `intercom watch` and `attach <name>`, and R9.
  - The README covers `watch`, `attach`, that `spawn_roots` must be set before any spawn works, and
    R7 and R9 next to R1 and R3.
  - The new `doctor` checks (§12).
  - **Exit:** `doctor` tests for each new check. The skill and README contain each item above
    (checked in review against this list).

The skill must cover (baseline from Stage 3; 4e adds the items listed above): discovering sessions with `list_sessions` before sending; explicit `reply`
over auto-reply (R2); `wait`/`await` loops and that `done: false` is not failure; `would_deadlock`
and answering with `reply`; ignoring a message id already handled (R6); not sending secrets; the
32 KiB limit.

## 15. Open threads

| # | Question | Blocks | Owner / trigger |
|---|---|---|---|
| O1 | ~~Claude channel push (S1)~~ resolved: works, see docs/spikes.md | — | done |
| O2 | ~~`codex queue` / Codex headless (S2)~~ resolved | — | done |
| O3 | ~~Codex hooks (S3)~~ resolved: Claude-compatible hooks after one-time trust | — | done |
| O4 | ~~Session-id discovery (S4)~~ resolved | — | done |
| O5 | ~~Claude resume / `-p` hooks (S5)~~ resolved | — | done |
| O6 | ~~Official hub domain~~ deployed at `intercom-hub.nolanmak7.workers.dev` (allowlisted); a custom domain and OAuth App (device flow) can follow | — | done |
| O7 | Codex skills directory: `${CODEX_HOME:-$HOME/.codex}/skills` | §12 step 5 | Recorded in S9 |
| ~~O8~~ | Resolved by S6 (docs/spikes.md): FAIL. Gemini CLI no longer serves personal Google accounts; Gemini stays headless-only with `streams`/`visibleSpawn` false. Google's replacement, the Antigravity CLI (`agy`), is a new agent profile tracked in its own issue. | — | done |
| ~~O9~~ | Resolved by S7 (docs/spikes.md). Past text: Claude/Codex: `stream-json` parity, `dontAsk` and the Codex non-prompting flags, the visible launch and join, first-launch dialogs (S7) | 4b, 4c (Claude fixtures), 4d | 4a |
| ~~O11~~ | Resolved by S9 (docs/spikes.md): Claude yes, Codex no, so Codex CLI mode stays refused. Past text: can every Codex run kind reach the daemon socket; does Claude honour `Bash(intercom agent:*)` in every mode without approving compound commands; what is Codex's shell timeout? | — | done |
| ~~O10~~ | Resolved by S7. Claude shows a workspace-trust dialog in an untrusted folder, and trusting a folder covers its subfolders. Codex shows none with `-a never -s …`. Rule: each `spawn_roots` entry must be trusted in Claude once (run `claude` there and accept). `doctor` reads `~/.claude.json` `projects[<root>].hasTrustDialogAccepted`, read-only, and warns per untrusted root. The daemon never writes agent config. Past text: First-launch trust dialogs in a fresh `spawn_roots` cwd. If S6/S7 find them, either pre-trust the cwd in the agent's own config (decided per agent, with the file and key named here), or accept that the first visible spawn in a new directory fails and shows the dialog text in `spawn_failed` | 4d for that agent | 4a result. Note that the timeout kills the pane, so nobody answers the dialog, and every visible spawn in that directory fails the same way, not only the first. Recommended per agent, from S7: pre-trust the cwd if the agent has a documented config key for it; else require a manual one-time step (run the agent once in each spawn root), which `doctor` reports. Codex's "Hooks need review" prompt (§6.4) is the same problem. `doctor` already checks `trusted_hash` |

★ = load-bearing.

## Changelog

- v0.10 (2026-12-09): switch hand-off. D33–D35, §8.6, Stage 7.

- v0.9 (2026-12-08): ask and switch. D29–D32, §8.5, Stage 6.

- v0.8 (2026-12-08): optional MCP. D26–D28, §8.4, Stage 5, O11.

- v0.7.1 (2026-12-08): D25 model backends (`spawn.model`, `glm`).
- v0.7 (2026-12-08): watch and visible spawn; designed, not built. Changes by section:
  - Decisions: D19–D24, and D11 gains `visible-spawn`.
  - §3 non-goals clarified and extended; §4 glossary (watch event, visible session, re-key).
  - §6.2 three connection kinds, the watch op and pending subscriptions.
  - §6.3 `starting` state, visible fields, re-key definition, rebinds.
  - §6.4 `INTERCOM_RUN` only for headless runs; §6.5 step 0 join; §6.7 Gemini row.
  - §7.1 spawn comment; §7.3 spawn row; §7.9 streaming, line reader and visible spawn; §7.11; §7.12.
  - §8.1 `send`/`list_sessions`; §8.3 `watch`, `attach` and spawn flags.
  - §10.2 `max_visible`; §10.3; §12 `doctor`.
  - R7–R9, Stage 4, O8–O10.

- v0.6 (2026-11-29): Gemini CLI and OpenCode support (§6.7): agent profiles, Gemini hook mapping and
  stop-hook continuation, OpenCode via its server API (2.x background service auto-attach; 1.18 via
  `ic-opencode`).
- v0.5 (2026-11-28): matches the implementation. Hook `hook_time` ordering and lazy Codex
  `SessionStart` (§6.4); transcript tail detects interrupts only (§6.4); `/clear` renames the old session
  (§6.4); `stop-hook` preferred at turn end (§7.3); `INTERCOM_AGENT_PID` (§6.5); Codex tool approvals and
  cask distribution (§12).
- v0.4 (2026-11-28): Stage 0 spike results (docs/spikes.md). Codex hooks and transcript markers
  (§6.4); session join via `CLAUDE_CODE_SESSION_ID` / pid walk (§6.5); `codex-queue` needs no launcher,
  tmux Enter delay (§7.3); Codex headless flags and permission-mode mapping (§7.9); `max_wait_s` 600
  with Codex `tool_timeout_sec` (§8.1); `ic-codex` dropped, Codex hook trust step (§12); O1–O5 closed.
- v0.3 (2026-11-28): resolved second fresh-eyes audit. Turn-start flag so our own hand-over doesn't
  end itself; transcript tail for interrupts; watchdog no longer changes session state; replies and
  spawns skip hub session resolution; sender outbox + hub re-ack (§7.10); hub stores status frames for
  offline devices; two-phase `stop-hook`; subscriptions keyed by pid, one live session per pid;
  headless run preempted by interactive resume; thread-based `would_deadlock` replaces `use_reply`;
  reply-delivery table; one producer per status; expiry only before delivery; daemon retention;
  presence from auto-response timestamps; `sessions_query`; `outdated` handling; D16 pass condition.
- v0.2 (2026-11-28): resolved first audit (fresh-eyes + 85-seam check). Session lifecycle with
  dormant/running-headless; per-message adapter selection (D11) and single in-flight gate (D12);
  `stop-hook` adapter; pull delivery removed (`peek_inbox`); reply storage and routing by session id;
  `cli` pseudo-session; full hub frame set and routing; at-least-once + dedup (D18); `~/.intercom/`
  layout (D17); hub identity overwrite of `from`; allowlist by id and on every connect; org gating cut
  to v2; device flow without client secret; headless run policy; S5 added.
- v0.1 (2026-11-28): first draft.

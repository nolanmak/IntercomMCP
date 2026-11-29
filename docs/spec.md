# IntercomMCP — Specification

Status: **v0.6** (implemented) (2026-11-28). This document is the source of truth. Coding agents build what is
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
| D11 | **Delivery is chosen per message, not per session** (§7.3). Push adapters for live sessions: `claude-channel`, `codex-queue`, `tmux`; turn-end adapter: `stop-hook`; dormant/spawn adapters: `claude-resume`, `codex-resume`. | A session's reachability changes over its life (channel subscribed or not, live or dormant); fixing the adapter at registration breaks that. |
| D12 | **Exactly one in-flight message per session.** A message is handed to a live session only when its `in_flight` slot is empty **and** its state is `idle` (the `stop-hook` adapter hands over at the instant the turn ends, §7.3). The slot is set at hand-over and cleared by `TurnEnded` (§7.4) or the watchdog; the state is changed only by real turn events, never by the watchdog. | Two conditions with separate owners: the slot tracks *our* message, the state tracks whether *any* turn is running. Neither can push into a running turn. |
| D13 | The **sending daemon** is the single home of a message's status and its reply (§8.2). The hub's metadata log is for operator debugging only; no client reads it. | Two homes for one fact drift apart. |
| D14 | Hub retention: the body is stored until the recipient device acks it (after the recipient's durable commit) or it expires; then deleted. Metadata without body (ids, from, to, status, timestamps) is kept 7 days, purged by alarm. | Minimise what the hub holds while guaranteeing at-least-once delivery. |
| D15 | Bodies are plain UTF-8 text, max **32 KiB** (bytes, body only, wrapper excluded). Prompts over the limit are rejected (`too_large`); replies over the limit are truncated by the replying daemon with a marker (§7.5). | Delegation prompts fit; losing a finished turn's work to a size error is worse than truncation. |
| D16 | Wire protocol: versioned JSON frames defined in `protocol/schema.json`. TS types are generated from the schema; Go types are hand-written. Fixtures in `protocol/fixtures/{valid,invalid,extra-fields}/`: both test suites must parse every valid fixture and re-serialise it to a JSON value **semantically equal** to the input (key order and absent-vs-null for optional fields ignored); reject every invalid fixture; and parse every extra-fields fixture successfully (unknown fields ignored, not round-tripped). Runs in CI. | Generation keeps TS exact; fixtures make Go drift fail the build. |
| D17 | All local files live in **`~/.intercom/`** (mode 0700) on both macOS and Linux: `config.toml`, `policy.toml`, `token`, `state.db`, `daemon.sock`, `logs/`. The device token is a 0600 file, not a keychain item. | One path avoids `$XDG_RUNTIME_DIR` being unset under SSH/cron. Keychain ACLs prompt again after every binary upgrade and a LaunchAgent can't answer the prompt. |
| D18 | Delivery is **at-least-once with dedup by message id** at every hop (hub, receiving daemon). | Reconnects and lost acks cause redelivery; dedup turns that into exactly-once processing. |

## 3. Non-goals (v1)

Not built, and not to be built by default:

- No file/attachment transfer. Point the receiver at a git branch or path instead.
- No streaming of partial output. The reply arrives when the receiver's turn ends.
- No interrupting a running turn. Delivery happens only when a session is not mid-turn (D12); the
  `stop-hook` adapter delivers *at* a turn's end, which is the boundary, not an interruption.
- No pulling of messages by the receiving agent. Messages reach a session only by delivery (§7.3);
  `peek_inbox` is read-only.
- No message cancel. A sender that stops waiting leaves the message live until it is answered or expires.
- No broadcast or group messages. One message, one recipient session.
- No web UI. CLI and MCP only.
- No Windows. macOS and Linux only.
- No agents beyond Claude Code, Codex, Gemini CLI and OpenCode (§6.7 says what adding one takes).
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
| **Session** | One Claude Code or Codex conversation known to a daemon. Identified by the agent's own id (`session_id`, the Claude session UUID or the Codex thread id) and a human `name`. |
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

`~/.intercom/daemon.sock` (0600). Newline-delimited JSON. Two connection types:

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

Exact request/response schemas live in `internal/sockapi/types.go` with tests; this section fixes the
set of operations and the two connection kinds.

**Hooks never fail the agent.** `intercom hook …` always exits 0, prints nothing to stdout (except the
`stop-hook` adapter's block decision, §7.3), and gives up after 2 s if the daemon is unreachable. The
daemon reconciles missed events on restart (§6.6).

### 6.3 Sessions

Session record: `session_id` (primary key), `agent` (`claude`|`codex`), `name`, `cwd`, `origin`
(`interactive`|`spawned`), `state`, `agent_pid` (null when dormant), `channel_capable` (bool, from the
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
| `idle` | Live, not in a turn | registration; `TurnEnded` in a live session | `busy` on turn start |
| `busy` | Live, in a turn | turn-start event (§6.4) or an adapter handing over a message | `idle` on `TurnEnded`; watchdog (§7.4) |
| `dormant` | Process gone, resumable | session end or dead pid, when the agent supports resume (always for Claude and Codex) and policy `resume_dormant = true` | `running-headless` on delivery; `idle` if a human resumes it interactively (a `SessionStart` with this `session_id`); `forgotten` |
| `running-headless` | A daemon-started resume/spawn run is executing | an adapter starting a headless run | `dormant` when the run exits; `idle` if a human resumes it interactively meanwhile (a `SessionStart` with this `session_id` from a non-`INTERCOM_RUN` process): the daemon kills the headless run (SIGTERM, then SIGKILL after 10 s) and fails its message with `preempted` |
| `forgotten` | Removed; name released | `intercom forget`; 14 days dormant with no activity; session end when `resume_dormant = false`; all dormant sessions when policy changes `resume_dormant` to false | — (record deleted after 7 days) |

Hooks for a `session_id` the daemon doesn't know (e.g. the daemon was down at `SessionStart`) register
it first, then apply the event.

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

**Daemon-started runs** (resume and spawn) set `INTERCOM_RUN=<message id>` and
`INTERCOM_SESSION_ID=<session_id>` in the child environment. Hook invocations that see `INTERCOM_RUN`
report nothing (the run's process exit is its `TurnEnded`), so headless runs never cause duplicate
registrations or double replies. The MCP server in such a run uses `INTERCOM_SESSION_ID` directly and
does **not** open a subscription (headless runs are never push targets).

### 6.5 Joining hooks and the MCP process to a session

Both hooks and `intercom mcp` must resolve to the same `session_id`.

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
| Gemini CLI | hooks in `~/.gemini/settings.json` (`hooksConfig.enabled`): `SessionStart`, `BeforeAgent`→turn start, `AfterAgent`→turn end (`prompt_response` is the text), `SessionEnd` | `tmux` | `stop-hook` (`AfterAgent` block); the continuation fires `BeforeAgent` again, so the hand-over waits for it | `gemini -p … -o json --resume <id>`; spawn `--session-id` | verified against @google/gemini-cli 0.71.1 source and unit tests; not yet run live (needs a Google login) |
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
  "spawn": null,                // {"agent":"claude"|"codex","cwd":"/abs/path"} for spawn requests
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
| spawn request | `claude-resume` / `codex-resume` in spawn mode | §7.9 | same |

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
flight: the in-flight message fails with `session_gone`; inbox messages fail with `session_gone` if the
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

- **Claude:** `claude -p --resume <session_id> --output-format json --permission-mode <mode>
  "<wrapped>"`; spawn uses `--session-id <new uuid>` instead of `--resume`. Reply text = the JSON
  `result` field; `is_error: true` or non-zero exit → `TurnEnded` with no text (→ failure per §7.5).
- **Codex:** resume = `codex exec --json --skip-git-repo-check -o <tmpfile> <sandbox flags> resume
  <session_id> "<wrapped>"` (exec-level flags go before `resume`, which rejects `-s`); spawn = `codex exec --json --skip-git-repo-check -o <tmpfile> <sandbox flags>
  "<wrapped>"`. Reply text = contents of `<tmpfile>`; non-zero exit or empty file → `TurnEnded` with
  no text. A spawned Codex session is registered under a provisional id `pending-<ulid>` and re-keyed
  when the first `--json` line `{"type":"thread.started","thread_id":…}` arrives.
- `headless_permission_mode` mapping: `default` → Claude `--permission-mode default`, Codex
  `-s read-only`; `edits` → Claude `--permission-mode acceptEdits`, Codex `-s workspace-write`;
  `bypass` → Claude `--permission-mode bypassPermissions`, Codex
  `--dangerously-bypass-approvals-and-sandbox`.
- `headless_permission_mode` values are an explicit per-agent mapping table (filled from S2/S5); an
  unknown value refuses the run (`rejected_by_policy`), never falls back to a permissive mode.
- Run in the session's `cwd` with env per §6.4. Policy: `headless_permission_mode` (default
  `default`: actions needing approval are denied and the agent reports that), `headless_timeout`
  (default 30 min, then the process is killed → `turn_timeout`), `max_headless` (default 2 concurrent
  per device; extra deliveries wait).
- **Spawn:** `send` with `spawn: {agent, cwd}` and `to` = a **device address** (`machine` or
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

### 7.10 Outbox (sending daemon)

Every prompt and reply a daemon sends to the hub is first committed to its outbox. Status `sent` =
written to the socket. Unacked outbox entries are resent, in order, after every reconnect and on
daemon start. The hub answers a duplicate `id` with the same `ack` again (§9.3), so resending is always
safe. An outbox entry not acked by `created_at + ttl_s` is marked `expired`. Local routing writes
straight to the target session's inbox in the same transaction and needs no outbox.

### 7.11 Daemon retention

Seen message ids (for dedup), the message log, stored replies and status: kept 14 days (above the
7-day maximum TTL), then purged daily.

## 8. Interfaces

### 8.1 MCP tools (`intercom mcp`)

| Tool | Args | Returns |
|---|---|---|
| `list_sessions` | `machine?` | visible sessions: address, agent, state, available adapters, cwd, last activity, `device_online` |
| `send` | `to`, `prompt`, `want_reply?` (default true), `wait?` (default true), `wait_s?`, `spawn?` | `{id, status, done, reply?, failure?, spawned_address?}` |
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
send <to> <prompt|-> [--wait] [--timeout DUR] [--no-reply] [--spawn-agent A --spawn-cwd DIR] |
status <id> | inbox [<session>] | name <new> | forget <session> | devices | revoke <machine> | mcp |
hook <agent> <event>`

- The CLI sends as the device's **`cli` pseudo-session** (address `machine/cli`, never deliverable,
  name reserved). Run inside an agent session (hooks resolve, §6.5), it sends as that session instead.
- Without `--wait`, `send` prints the message id once it is `sent` (or `at_device` locally) and exits
  0; with `--wait` it waits for a terminal status. (The CLI defaults to not waiting because it is
  usually used from scripts; the MCP tool defaults to waiting because agents usually want the answer.)
- `--timeout` is a Go duration (default `30m`). On timeout: prints the id, exit code 3; the message
  continues. Exit 0 = replied/delivered, 1 = failed/expired (reason on stderr), 2 = usage error.
- `inbox` shows waiting messages for a session (default: the current one) without delivering them.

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
including headless resumes, and sessions often run with broad permissions. That is code execution on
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
  5. Write the embedded skill to `~/.claude/skills/intercom/SKILL.md` and to Codex's skills directory
     (path verified in Stage 3). Overwrites only files containing intercom's marker line.
- **`intercom doctor`**: daemon running (and linger on Linux), hub reachable, signed in, hooks and MCP
  present for each installed agent, agent versions, launchers present, policy parses, adapters
  available per live session.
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

The skill must cover: discovering sessions with `list_sessions` before sending; explicit `reply`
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
| O7 | Codex skills directory | §12 step 5 | Stage 3 |

★ = load-bearing.

## Changelog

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

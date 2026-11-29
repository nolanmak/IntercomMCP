# IntercomMCP — Specification

Status: **draft v0.2** (2026-11-28). This document is the source of truth. Coding agents build what is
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
| D12 | **Exactly one in-flight message per session.** A message is handed to a session only when it has no in-flight message and is not busy with a human turn. The in-flight slot is cleared only by a `TurnEnded` event (§7.4) or the turn watchdog. | One gate instead of two (session state *and* a delivery rule) that could disagree. Makes reply attribution sound. |
| D13 | The **sending daemon** is the single home of a message's status and its reply (§8.2). The hub's metadata log is for operator debugging only; no client reads it. | Two homes for one fact drift apart. |
| D14 | Hub retention: the body is stored until the recipient device acks it (after the recipient's durable commit) or it expires; then deleted. Metadata without body (ids, from, to, status, timestamps) is kept 7 days, purged by alarm. | Minimise what the hub holds while guaranteeing at-least-once delivery. |
| D15 | Bodies are plain UTF-8 text, max **32 KiB** (bytes, body only, wrapper excluded). Prompts over the limit are rejected (`too_large`); replies over the limit are truncated by the replying daemon with a marker (§7.5). | Delegation prompts fit; losing a finished turn's work to a size error is worse than truncation. |
| D16 | Wire protocol: versioned JSON frames defined in `protocol/schema.json`. TS types are generated from the schema; Go types are hand-written. Both test suites parse and re-serialise every file in `protocol/fixtures/` (valid and invalid cases) in CI. | Generation keeps TS exact; fixtures make Go drift fail the build. |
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
- No agents other than Claude Code and Codex (the adapter interface allows adding them).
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
- **Subscription** (long-lived): opened by each `intercom mcp` process with
  `{"op":"subscribe","session_id":…,"channel":bool}`. The daemon streams `{"op":"deliver",…}` events
  on it; the MCP process answers each with `{"op":"delivered","id":…}` once it has emitted the channel
  notification. Closing the connection unsubscribes.

Exact request/response schemas live in `internal/sockapi/types.go` with tests; this section fixes the
set of operations and the two connection kinds.

**Hooks never fail the agent.** `intercom hook …` always exits 0, prints nothing to stdout (except the
`stop-hook` adapter's block decision, §7.3), and gives up after 2 s if the daemon is unreachable. The
daemon reconciles missed events on restart (§6.6).

### 6.3 Sessions

Session record: `session_id` (primary key), `agent` (`claude`|`codex`), `name`, `cwd`, `origin`
(`interactive`|`spawned`), `state`, `agent_pid` (null when dormant), `channel_capable` (bool, from the
MCP subscription), `tmux` (`{socket, pane}` or null), `codex_thread` (Codex only), `transcript_path`,
`in_flight` (message id or null), `in_flight_since`, `handling_hops`, `handling_thread`, timestamps.

States (daemon-local; unrelated to message status in §8.2):

| State | Meaning | Entered by | Left by |
|---|---|---|---|
| `idle` | Live, not in a turn | registration; `TurnEnded` in a live session | `busy` on turn start |
| `busy` | Live, in a turn | turn-start event (§6.4) or an adapter handing over a message | `idle` on `TurnEnded`; watchdog (§7.4) |
| `dormant` | Process gone, resumable | session end or dead pid, when the agent supports resume (always for Claude and Codex) and policy `resume_dormant = true` | `running-headless` on delivery; `idle` if a human resumes it interactively (a `SessionStart` with this `session_id`); `forgotten` |
| `running-headless` | A daemon-started resume/spawn run is executing | an adapter starting a headless run | `dormant` when the run exits |
| `forgotten` | Removed; name released | `intercom forget`; 14 days dormant with no activity; session end when `resume_dormant = false` | — (record deleted after 7 days) |

Every transition into `forgotten`, and every transition from a live state to `dormant` while a message
is in flight, fails that session's in-flight and inbox messages as defined in §7.6.

### 6.4 Registration and turn events per agent

**Claude Code** (hooks installed by `setup`, all running `intercom hook claude <event>`):

| Hook | Daemon action |
|---|---|
| `SessionStart` (`source` = `startup`) | Register new session, `idle`. |
| `SessionStart` (`source` = `resume`) | If the `session_id` is known: set live, `idle`, update `agent_pid`. Else register. |
| `SessionStart` (`source` = `clear`) | A new `session_id` in the same process: register it (inheriting the old session's `name`); the old session goes `dormant`. |
| `SessionStart` (`source` = `compact`) | No-op except refreshing `transcript_path`. |
| `UserPromptSubmit` | `busy` (turn start). |
| `Stop`, `StopFailure` | `TurnEnded` (§7.4) with the hook payload's last assistant message if present. `Stop` may also run the `stop-hook` adapter (§7.3). |
| `SessionEnd` | `dormant` or `forgotten` per §6.3. |

**Codex**: equivalent events from Codex's `hooks` feature. Exact event names, payload fields, and
whether a turn-end event carries the final assistant text are Stage 0 spike **S3**. If Codex has no
usable turn-end hook, the daemon watches the session's rollout/transcript file for turn completion
instead (S3 records the file and the completion marker).

**Daemon-started runs** (resume and spawn) set `INTERCOM_RUN=<message id>` and
`INTERCOM_SESSION_ID=<session_id>` in the child environment. Hook invocations that see `INTERCOM_RUN`
report nothing (the run's process exit is its `TurnEnded`), so headless runs never cause duplicate
registrations or double replies. The MCP server in such a run uses `INTERCOM_SESSION_ID` directly.

### 6.5 Joining hooks and the MCP process to a session

Both hooks and `intercom mcp` must resolve to the same `session_id`.

1. If `INTERCOM_SESSION_ID` is set, use it.
2. Else, if the agent exposes its session id to child processes (S4 checks Claude and Codex), use it.
3. Else, walk up the process tree to the nearest ancestor that is the agent process (S4 records how to
   recognise it for native, npm and Homebrew installs) and look up the session by `agent_pid`.

An MCP process that can't resolve a session still allows `send` and `await`; the sender is then the
device's `cli` pseudo-session (§8.3). `reply`, `peek_inbox` and `set_name` return an error saying hooks
are missing and to run `intercom setup`.

### 6.6 Liveness and restart

- Every 30 s the daemon checks `agent_pid` of live sessions; a dead pid is treated as `SessionEnd`.
- On daemon start: re-check every live session's pid; for each session with an `in_flight` message,
  if the pid is alive keep it (the watchdog will clear it if the turn already ended), else apply §7.6.
  Running-headless sessions whose child is gone go `dormant` and their in-flight message fails with
  `adapter_error`.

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
| `idle` | `claude-channel` | Claude session has an MCP subscription with `channel: true` | `deliver` event to the subscribed MCP process, which emits the channel notification carrying the wrapped message (§7.8); hand-over = the MCP's `delivered` ack |
| `idle` | `codex-queue` | Codex session with known `codex_thread` reachable via `codex queue` (S2) | `codex queue --thread <codex_thread> --message <wrapped>`; exit 0 = hand-over |
| `idle` | `tmux` | `tmux` recorded, pane exists, pane's process tree contains `agent_pid` | `tmux -S <socket> load-buffer -` (wrapped text on stdin) then `paste-buffer -p -t <pane>` (bracketed paste, so newlines don't submit) then `send-keys -t <pane> Enter` |
| `busy` (Claude) | `stop-hook` | always, for live Claude sessions | when that turn's `Stop` hook runs and the inbox is non-empty, the hook prints `{"decision":"block","reason":<wrapped message>}`; the session continues with it as its next input. Hand-over = hook printed it. |
| `dormant` | `claude-resume` / `codex-resume` | policy `resume_dormant = true` and fewer than `max_headless` runs active | start headless run (§7.9); hand-over = process started |
| spawn request | `claude-resume` / `codex-resume` in spawn mode | §7.9 | same |

- **`stop-hook` ordering.** The `Stop` hook makes one socket call; the daemon first processes
  `TurnEnded` for the current in-flight message (clearing it and capturing its reply, §7.4–7.5), then,
  if the inbox has a deliverable message and no other adapter is preferred for an idle session, hands
  it over through the hook's response. So D12 holds: the slot is empty at the instant of hand-over.
  The hook still blocks when Claude's `stop_hook_active` is true; the loop is bounded by the inbox.
- On hand-over the daemon sets `in_flight`, `in_flight_since`, `handling_hops`, `handling_thread`, sets
  state `busy` (or `running-headless`) **in the same transaction**, and marks the message `delivered`.
  This closes the gap between hand-over and the agent's own turn-start hook.
- If no adapter is available the message waits in the inbox. If an adapter returns an error, the
  message stays in the inbox, the error is logged, and the next attempt happens on the next state
  change or after 30 s; after 3 failed attempts it fails with `adapter_error`.
- An idle live Codex session with no `codex-queue` and no `tmux`, or an idle live Claude session with
  no channel subscription and no `tmux`, can only receive via `stop-hook` (Claude) at its next turn
  end. `intercom sessions` shows each session's currently available adapters so this is visible.

### 7.4 Turn end and the watchdog

`TurnEnded(session_id, text?)` has exactly three producers: the `Stop`/`StopFailure` hooks (Codex
equivalent per S3), the exit of a daemon-started headless run (text = the run's result, §7.9), and the
watchdog. It clears `in_flight`, sets state `idle` (or `dormant` after a headless run), and runs reply
capture (§7.5) for the in-flight message.

Watchdog: if a session has had an in-flight message for longer than `turn_timeout` (policy, default 30
min) and its transcript file hasn't been written for 5 min, the daemon emits `TurnEnded` with no text
and fails the message with `turn_timeout`. Also, a `UserPromptSubmit` (a human started a new turn) while
a message is in flight and the previous turn's `Stop` was never seen counts as `TurnEnded` with no text
for the in-flight message.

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
- **On arrival at the sending daemon** the reply is stored against the prompt id and the prompt's
  status becomes `replied` (D13). From then on `await`/`status` return it. If the original sender was a
  session that is not currently blocked in `send`/`await` for that id, the daemon also delivers the
  reply into that session as a message (via §7.3) after a 120 s grace period, unless an `await`
  collected it first. Replies to the `cli` pseudo-session are never delivered; they are read with
  `intercom status <id>`. A reply whose target session has been forgotten is kept in the log only.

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
- **Direct cycle rule:** a session handling message M may not `send` a prompt to M's sender with
  `wait`; it gets error `use_reply` (M's sender is blocked waiting on it). Longer cycles are bounded by
  the hop limit and timeouts.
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
- **Codex:** `codex exec resume <codex_thread> …` / `codex exec …` for spawn; exact flags, how the
  final message is read (e.g. an output-last-message file), and how the new thread id is learned are
  spike **S2** results.
- Run in the session's `cwd` with env per §6.4. Policy: `headless_permission_mode` (default
  `default`: actions needing approval are denied and the agent reports that), `headless_timeout`
  (default 30 min, then the process is killed → `turn_timeout`), `max_headless` (default 2 concurrent
  per device; extra deliveries wait).
- **Spawn:** `send` with `spawn: {agent, cwd}` and `to` = `machine/` (the session part is ignored).
  The target daemon resolves `cwd` with `realpath`; it must be inside a `realpath` of an entry in
  policy `spawn_roots` (default empty = spawning disabled), else `rejected_by_policy`. A cwd that
  doesn't exist → `spawn_failed`. The new session is registered (`origin: spawned`, name per §5) before
  the run starts, and its address is returned to the sender in the status (§8.2). After the run it is
  `dormant` like any other.
- Resume is only used for `dormant` sessions, so a headless run never runs concurrently with a live
  interactive copy of the same session. (S5 verifies that resume keeps the `session_id`.)

## 8. Interfaces

### 8.1 MCP tools (`intercom mcp`)

| Tool | Args | Returns |
|---|---|---|
| `list_sessions` | `machine?` | visible sessions: address, agent, state, available adapters, cwd, last activity, `device_online` |
| `send` | `to`, `prompt`, `want_reply?` (default true), `wait?` (default true), `wait_s?` (default 50, clamped 1–600), `spawn?` | `{id, status, done, reply?, failure?}` |
| `await` | `id`, `wait_s?` (default 50, clamped 1–600) | same shape |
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

Status events from the hub (`stored_at_hub`) and the receiving daemon (`at_device`, `delivered`,
`failed`) move the status forward only (late or duplicate events are ignored). Local routing goes
`created → at_device → …`. Terminal: `replied`, `delivered` (when `want_reply: false`), `failed`,
`expired`. Expiry is decided by whichever side holds the message at `expires_at` (hub, receiving daemon)
and reported back; the sending daemon also marks a non-terminal message `expired` at
`expires_at + 5 min` if it heard nothing.

Failure reasons (closed list): `no_such_session`, `ambiguous_session`, `session_gone`,
`rejected_by_policy`, `rejected_cross_user`, `rate_limited`, `too_large`, `hop_limit`, `use_reply`
(returned as a tool error, not a status), `adapter_error`, `spawn_failed`, `turn_timeout`,
`turn_ended_without_reply`, `device_revoked`, `expired`.

### 8.3 CLI

`intercom login [--hub URL] [--machine NAME] | logout | setup [--dry-run] | doctor | daemon | sessions |
send <to> <prompt|-> [--wait] [--timeout DUR] [--no-reply] [--spawn-agent A --spawn-cwd DIR] |
status <id> | inbox [<session>] | name <new> | forget <session> | devices | revoke <machine> | mcp |
hook <agent> <event>`

- The CLI sends as the device's **`cli` pseudo-session** (address `machine/cli`, never deliverable,
  name reserved). Run inside an agent session (hooks resolve, §6.5), it sends as that session instead.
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
`{upsert|remove}`); `sessions_view` (hub → daemon on request: all of the user's sessions with
`device_online`); `envelope` (either direction); `ack` (`{id}`; receiver → hub after durable commit;
hub → sender meaning "stored"); `status` (`{id, status, failure?, spawned_address?}`, either
direction, routed to the sender's device); `error` (`{code, message, id?}`); `revoked` (hub → daemon,
then close). Keepalive: the daemon sends `ping` every 30 s, answered by the hub's WebSocket
auto-response without waking the DO; a device is offline after 90 s without a ping or on close.

### 9.3 Routing in `UserHub`

On `envelope` from a device:
1. Dedup by `id` (seen ids kept 7 days with the metadata).
2. Overwrite `from.*` (§7.1); resolve `to.login` via `Directory`; if it is a different user →
   `status failed rejected_cross_user` to the sender (the v1 check is the function
   `authorizeRecipient()`; v2 replaces its body).
3. Resolve `to.machine` to a device; unknown → `no_such_session`. Resolve `to.session` against that
   device's last `sessions_sync`; unknown → `no_such_session`. If the target device is offline, the
   last synced list is used.
4. Enforce the per-user rate limit and size limit.
5. Set `expires_at` = now + `ttl_s`; store in SQLite; `ack` the sender; set an alarm for the earliest
   expiry; forward to the target device if online.
6. On the target's `ack`: delete the body, keep metadata, send `status at_device` to the sender.
7. On reconnect of a device, forward all its stored messages in order.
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
  delivery**. Checks: `from.user_id` equals this device's `user_id` (D10); `receive`; `deny.cwd`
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
- **Allowlist** (hub env `ALLOWED_GITHUB_IDS`, comma-separated numeric ids; empty = open sign-up) is
  checked at exchange **and on every `/v1/connect`**, so removing an id cuts off all its devices at
  their next connection; removing it also closes current sockets on the next alarm tick (≤ 60 s).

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

## 12. Install and setup

- **Repo layout:** `cmd/intercom/` (main), `internal/{daemon,sockapi,store,adapters,hooks,mcp,policy,
  transport,cli}`, `hub/` (Worker, `wrangler.toml`), `protocol/` (schema + fixtures), `skill/SKILL.md`
  (embedded into the binary with `go:embed`), `docs/`, `spikes/`, `test/e2e/`. Module path
  `github.com/nolanmak/IntercomMCP`.
- **Distribution:** goreleaser → GitHub Releases (darwin/linux × amd64/arm64) and a Homebrew tap
  `nolanmak/tap/intercom`; `go install github.com/nolanmak/IntercomMCP/cmd/intercom@latest`. The default
  hub URL is a source constant (so `go install` builds get it too).
- **`intercom setup`** (idempotent; prints each change; `--dry-run`):
  1. `login` if not signed in (skippable with `--local` for single-device use).
  2. Install and start the daemon service (§6.1).
  3. Claude: add the hooks of §6.4 to `~/.claude/settings.json` and register `intercom mcp` as a
     user-scope MCP server (`claude mcp add --scope user`). Codex: hooks and `[mcp_servers.intercom]` in
     `~/.codex/config.toml` (hook events per S3). intercom's hook entries are recognised by the command
     prefix `intercom hook`; other hooks are preserved.
  4. Install launchers into `~/.local/bin`: `ic-claude` (runs `claude` with intercom's channel enabled,
     flags per S1) and `ic-codex` (runs `codex` attached so `codex queue` reaches it, per S2). Plain
     `claude` and `codex` are not wrapped; sessions started without the launchers still work via
     `stop-hook`/`tmux`/resume, just without idle push.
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
outside senders, an approval gate, and device signing. v1 already has, so v2 adds without breaking v1
fields: user ids in addresses and envelopes; the envelope `v` field; the reserved `trust` attribute;
recipient authorisation isolated in `authorizeRecipient()`; a sectioned policy file. v2 will add new
fields (device public keys at registration, an optional envelope signature, an approval status) and
tables; it gets its own spec amendment before any of it is built.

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
- **S5** Claude resume: `claude -p --resume` keeps the `session_id`; hooks fire in `-p` runs (and
  `INTERCOM_RUN` suppression works); `/clear` and `StopFailure` payloads. → §6.4, §7.9.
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
over auto-reply (R2); `wait`/`await` loops and that `done: false` is not failure; `use_reply`; not
sending secrets; the 32 KiB limit.

## 15. Open threads

| # | Question | Blocks | Owner / trigger |
|---|---|---|---|
| O1 ★ | Claude channel push for our MCP server (S1) | `claude-channel`, `ic-claude` | Stage 0 |
| O2 ★ | `codex queue` into an interactive TUI; Codex headless details (S2) | `codex-queue`, `codex-resume`, `ic-codex` | Stage 0 |
| O3 ★ | Codex turn-end hook or transcript marker (S3) | Codex busy/idle, auto-reply, `stop-hook`-equivalent for Codex | Stage 0 |
| O4 | Session-id discovery (S4) | §6.5 | Stage 0 |
| O5 | Claude resume and hook behaviour in `-p` (S5) | §7.9, headless dedup | Stage 0 |
| O6 | Official hub domain | default hub URL constant | Nolan, before Stage 3 |
| O7 | Codex skills directory | §12 step 5 | Stage 3 |

★ = load-bearing.

## Changelog

- v0.2 (2026-11-28): resolved first audit (fresh-eyes + 85-seam check). Session lifecycle with
  dormant/running-headless; per-message adapter selection (D11) and single in-flight gate (D12);
  `stop-hook` adapter; pull delivery removed (`peek_inbox`); reply storage and routing by session id;
  `cli` pseudo-session; full hub frame set and routing; at-least-once + dedup (D18); `~/.intercom/`
  layout (D17); hub identity overwrite of `from`; allowlist by id and on every connect; org gating cut
  to v2; device flow without client secret; headless run policy; S5 added.
- v0.1 (2026-11-28): first draft.

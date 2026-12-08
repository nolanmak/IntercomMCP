# Stage 0 spike results (2026-11-28)

Versions: Claude Code 2.1.332, Codex CLI 0.153–0.164 (TUI tested on 0.161). Scripts in `spikes/`.
Run on the MacBook (model turns) and the Mac mini (plumbing; its Claude pool token had expired, so
pushed turns there failed at the API, after the hooks had already proven the push).

## S1 — Claude channel push: PASS

- An MCP stdio server that declares `capabilities.experimental["claude/channel"] = {}` and sends
  `{"method":"notifications/claude/channel","params":{"content":…,"meta":{…}}}` injects a turn into an
  **idle** interactive session. The model answered `NONCE-4417`.
- Launch: `claude --dangerously-load-development-channels server:<name>` (non-allowlisted servers need
  this flag; `--channels` is allowlist-only). Two one-time confirmations appear: workspace trust and a
  "Loading development channels" warning. The banner warns `no MCP server configured with that name`
  when the server comes from `--mcp-config`, but delivery works anyway.
- `meta` keys must be identifiers (letters/digits/underscore); they become attributes on a
  `<channel>` tag.
- **A notification sent before the client's `notifications/initialized` is silently dropped.** The
  MCP server must queue pushes until initialized.
- Pushed turns fire `UserPromptSubmit` and `Stop` like typed turns.
- MCP tool-call timeout: Claude Code's default is far above 10 minutes, so `max_wait_s = 600` for
  Claude.

## S2 — Codex delivery: PASS (no launcher needed)

- `codex queue --thread <thread_id> --message <text>` delivers into a **normally launched**
  interactive Codex TUI. It prints `Queued message <id> for thread <thread>.` and exits within a
  second. The queued turn fires `UserPromptSubmit` and `Stop`. No `ic-codex` launcher is needed.
- Thread id = the hook payload's `session_id` (a UUIDv7). Codex does **not** export a session id to
  child processes, so its MCP server joins by process tree.
- Headless: `codex exec --json -s <sandbox> -o <file> "<prompt>"`; the first JSON line is
  `{"type":"thread.started","thread_id":…}` (spawn learns the id there). Resume:
  `codex exec resume <thread_id> -o <file> "<prompt>"`; `-o` writes the final assistant message.
  `--skip-git-repo-check` is needed outside git repos.
- MCP tool-call timeout: Codex's default per-server `tool_timeout_sec` is 60 s. `setup` sets
  `tool_timeout_sec = 660` for the intercom server, so `max_wait_s = 600` for Codex too.

## S3 — Codex hooks: PASS, with a trust step

- Codex hooks use the same shape as Claude's: events `SessionStart`, `UserPromptSubmit`, `Stop`,
  `Interrupt`, `SessionEnd` (plus tool/compact/subagent events); payload has `session_id`,
  `turn_id`, `transcript_path`, `cwd`, `hook_event_name`, `stop_hook_active`,
  `last_assistant_message`; `Stop` accepts `{"decision":"block","reason":…}`.
- Configured in `config.toml` as `[[hooks.<Event>]]` with `[[hooks.<Event>.hooks]] type="command"`.
- **Hooks don't run until trusted.** The TUI shows "Hooks need review" on first launch; choosing
  "Trust all" writes `[hooks.state."<file>:<event>:<i>:<j>"] trusted_hash = "sha256:…"`. `setup`
  must tell the user to launch Codex once and trust intercom's hooks; `doctor` checks for the
  `trusted_hash` entries.
- Transcript: `$CODEX_HOME/sessions/YYYY/MM/DD/rollout-<ts>-<thread_id>.jsonl`.

## S4 — Session-id discovery: PASS

- Claude: hooks **and** MCP children get `CLAUDE_CODE_SESSION_ID`; hooks also get `CLAUDE_PID`.
  MCP servers' parent pid is the `claude` process. Use the env var.
- Codex: no env var; the hook's parent pid and the MCP server's parent pid are the `codex` process.
  Join by `agent_pid` (parent-pid walk to the nearest `codex`/`claude` process).

## S5 — Claude resume, interrupts, Stop-hook delivery: PASS

- `claude -p --resume <id> --output-format json` keeps the same `session_id` and remembers context.
  JSON has `result`, `session_id`, `is_error`, `stop_reason`.
- Hooks (`SessionStart`, `UserPromptSubmit`, `Stop`, `SessionEnd`) fire inside `-p` runs, so
  `INTERCOM_RUN` suppression is required.
- **Esc interrupt fires no `Stop` hook.** The transcript gets a `user` entry whose text is
  `[Request interrupted by user]` with an `interruptedMessageId` field. A completed turn ends with a
  `system` entry of `subtype: "turn_duration"` (after `stop_hook_summary`).
- `Stop` hook printing `{"decision":"block","reason":"…"}` makes the session continue with the reason
  as input; the next `Stop` has `stop_hook_active: true` and `last_assistant_message` = the answer
  (`NONCE-9921`). A Stop-hook delivery does **not** fire `UserPromptSubmit`.

## tmux notes

- Sending text then Enter immediately: Codex's TUI treats the burst as a paste and swallows the Enter.
  The adapter must wait ~300 ms after pasting before sending Enter.
- tmux's server socket must be found from `$TMUX` (`<socket>,<pid>,<session>`), not assumed default.

# Stage 4a spike results (2026-12-08)

Versions: Claude Code 2.1.339, Codex CLI 0.174.0, tmux 3.6a, macOS. Scripts: `spikes/s7_stream_parity.sh`,
`spikes/s7_visible.sh`.

## S7 — Claude/Codex streaming and visible launch: PASS (Claude `edits` refused)

**Claude `stream-json` parity (D20): PASS.** `-p --output-format stream-json --verbose` and `--output-format json`
gave the same reply text and the same outcome in every case:

| Case | `json` | `stream-json` (last `"type":"result"` line) |
|---|---|---|
| success | exit 0, `NONCE-71` | exit 0, `NONCE-71` |
| Bash denied, `--permission-mode default` | exit 0, `DENIED`, `is_error` false | same, `permission_denials` has 1 entry |
| Bash denied, `--permission-mode dontAsk` | same | same |
| `--resume <unknown id>` | exit 1, stdout empty | exit 1; a `result` line with `errors`, `startup_failure_reason: resume_target_not_found` |

- Line types seen: `system/hook_started`, `system/hook_response`, `system/init`, `assistant`, `user` (tool results),
  `rate_limit_event`, `result/success`.
- A `tool_result` block carries only `tool_use_id`, not the tool name. The normalizer keeps a per-run
  id→name map (§7.12).
- Headless `--permission-mode default` is still accepted (exit 0), even though `--help` no longer lists it. The
  v0.6 mapping stays.

**Visible launch (§7.9).** The exact launch is `tmux new-session -P -F …`, an argv `sh -c` prompt-file
wrapper, `env -u INTERCOM_RUN -u INTERCOM_SESSION_ID INTERCOM_SPAWN=…`, and `remain-on-exit on`.

- **Claude:**
  - `claude --session-id <uuid> --permission-mode dontAsk "<prompt>"` starts the TUI with the prompt as
    the first turn and answers it.
  - The session id in the hook payload equals the `--session-id` passed.
  - `SessionStart`, `UserPromptSubmit` and `Stop` fire, and every hook sees `INTERCOM_SPAWN`.
  - Each hook's parent pid is the pane pid: the agent is exec'd as the pane process.
  - Time to `SessionStart`: under 1 s once the folder is trusted.
- **Claude, interactive `dontAsk`:** a Bash call is "Not run · permission denied … don't ask mode", with
  no prompt, and the model replies `DENIED`.
- **Claude, interactive `bypassPermissions`:** no confirmation dialog on this machine (the bypass warning
  had been accepted before). A machine that never accepted it may show it once (O10).
- **Claude, interactive `edits`:** no mode both auto-accepts edits and never asks (`acceptEdits` still asks
  for Bash). The D23 cell stays blank, so it is refused.
- **Codex:**
  - `codex -a never -s read-only "<prompt>"` starts and answers, and the hooks fire (the daemon saw
    `UserPromptSubmit` and `Stop` with the right text).
  - **The hooks run in the shared Codex app-server daemon**
    (`~/.codex/packages/app-server-daemon/…/codex app-server`). That process is not in the pane's
    process tree, and its environment has no `INTERCOM_SPAWN`. **Neither the token nor the pane-pid
    match can join a Codex visible spawn.**
  - The hook payload's `transcript_path` (the rollout file) holds the first user message, which
    contains the wrapper's `id="msg_…"`. §6.5 step 0 gains a third match, by message id.
- **Codex, `-a never -s read-only`:** a write is denied without a prompt and the model replies `DENIED`.
- **Trust dialogs in a fresh cwd (O10):**
  - **Claude:** shows "Accessing workspace … Is this a project you … trust?" and no hook fires until it
    is answered. Trusting a folder also covers its subfolders: a child of a trusted folder showed no
    dialog.
  - **Codex** (`-a never -s …`, non-git folder): no dialog.

## S6 — Gemini: NOT RUN

The Stage 4a environment has no Gemini CLI on PATH. S6 requires an installed CLI and a Google
login (O8, needs-nolan). All live checks below are **not run**.

| Check | Evidence to record on a live run |
|---|---|
| Streaming parity (D20) | Event names, assistant text, terminal result and errors. Compare exit status, reply and outcome with JSON for success, an unknown session and a tool approval probe. |
| Visible launch (§7.9) | Match the hook payload's session ID to the requested UUID. Check that `BeforeAgent` and `AfterAgent` both fire, both see the spawn token, and their recorded ancestry includes the pane PID. |
| Interactive permissions (D23) | Test candidate flags for each mode. Record whether a read, a file edit and a shell call run or are denied without a permission prompt. Confirm `--approval-mode yolo` for bypass. |
| Fresh workspace trust (O10) | Capture any trust or confirmation dialog before answering it. Record whether the turn and hooks can start without input. |

- Run `spikes/s6_stream_parity.sh` on a signed-in test machine. It keeps stdout, stderr and exit status
  for each format. Use the raw captures if the printed event summary leaves out a record or payload.
- Run `spikes/s6_visible.sh '<prompt>' --approval-mode <mode>` separately with the candidates
  `default`, `auto_edit` and `yolo`. Each run creates a fresh cwd and prints the pane PID and
  commands to capture, attach and clean up. Ask the agent to read `probe.txt`, create a scratch
  file with its edit tool, and run a harmless shell command such as `printf S6-TOOL`. Check the
  captured pane for prompts and use the hook log to confirm turn completion. If a trust dialog
  blocks the launch, record it before accepting it interactively to continue the permission check.
  A candidate that prompts for tool permission leaves its D23 cell blank.

Per §14 Stage 4a, Gemini keeps `-o json`, emits no stream-derived run events and is refused
visible spawn until S6 passes. Stages 4b–4e can proceed.

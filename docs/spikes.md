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

Gemini CLI is not installed on the test machine and needs a Google login (O8, needs-nolan). Per §14 4a,
Gemini keeps `-o json`, emits no stream-derived run events and is refused visible spawn until S6 passes.

## S6 — Gemini CLI: FAIL (personal accounts discontinued) (2026-12-08)

Gemini CLI 0.72.1, signed in with a personal Google account (`oauth-personal`):

- Every `gemini -p` run (`-o json` and `-o stream-json`) exits 1 with *"This client is no longer
  supported for Gemini Code Assist for individuals. To continue using Gemini, please migrate to the
  Antigravity suite of products."* Google stopped serving Gemini CLI for individual, Google AI Pro and
  Ultra accounts (reported as 2026-06-18). Standard/Enterprise licences and paid API keys reportedly
  still work; neither was available to test.
- Headless runs also now refuse an untrusted folder unless given `--skip-trust` or
  `GEMINI_CLI_TRUST_WORKSPACE=true`. intercom's Gemini headless resume/spawn (§7.9) passes neither, so it
  would fail in any folder not trusted interactively, even with a working account.

Result: Gemini keeps `streams = false` and `visibleSpawn = false`. Google's replacement for individual
accounts is the Antigravity CLI (`agy`), which documents `-p` with `--output-format stream-json`,
`--conversation <id>` resume, MCP servers and lifecycle hooks; supporting it is a new agent profile
(tracked separately), not a change to this spike.

## S8 — Antigravity CLI: PASS, no visible spawn (2026-12-27)

`agy` 1.5.26 (Homebrew), macOS, real signed-in runs in disposable folders.

- **Hooks:** read from `~/.gemini/config/hooks.json` and from a workspace's `.agents/hooks.json`, as
  `{"<set name>": {"<event>": [{"type":"command","command":"…"}]}}`. `SessionStart`, `PreInvocation`, `PostInvocation` and
  `Stop` fire, headless and interactive. `UserPromptSubmit` and `SessionEnd` do not fire from there.
- **Payloads:** all carry `conversationId`, `rootConversationId`, `cwd`, `transcriptPath` and `lastUserInput`.
  `PreInvocation` adds `invocationNum`, which is 0 for the first model call of a turn. `Stop` adds `terminationReason` and
  `fullyIdle`, but not the final text. The transcript is complete when `Stop` fires, and its last
  `PLANNER_RESPONSE` holds that text.
- **Turn-end delivery works:** a `Stop` hook printing `{"decision":"block","reason":"…"}` made agy continue with the
  reason and stop again. The continuation starts with `PreInvocation` at `invocationNum` 1.
- **Background commands:** agy puts a slow command in the background and stops with `fullyIdle: false`. When the
  command ends it goes on by itself, from `invocationNum` 0. Delivering at the first stop gave the sender the answer
  to the wrong prompt.
- **Interrupt (Esc):** no hook fires.
- **`stream-json`:** `init`, `step_update` (`agent_response` pieces, `tool` start and end with parameters, output or
  error) and `result`. A refused tool ends with `SUCCESS` and an empty response. An unknown conversation exits 1 with
  `status: "ERROR"`. The recorded lines are in `internal/daemon/testdata/agy`.
- **Untrusted folder:** headless runs work without a trust prompt.
- **Interactive launch:** `agy -i "<prompt>"` starts in tmux with a first prompt, after a setup wizard and a trust
  dialog on first use. In `--mode plan` it asked before `ls -la`, so no safe mode is prompt-free (D23).
- **Process name:** Homebrew's `agy` runs a binary named `antigravity`.

To repeat it, use [s8_agy.sh](../spikes/s8_agy.sh) with a signed-in CLI and a disposable workspace. Output files are
private by default. Before sharing fixtures, redact local paths and account data, preserving the event fields and
ordering.

1. Run `spikes/s8_agy.sh help /absolute/path/to/capture`. Record the CLI version and use its help
   to identify supported trust, permission, launch and session-ID flags. Confirm the MCP file
   location and entry shape by registering a harmless local MCP server in the disposable setup.
2. Run `spikes/s8_agy.sh headless /absolute/path/to/capture`. Each format starts in its own
   fresh directory with stdin closed. Compare the replies, exit statuses, and whether the shell
   tool created the marker. Repeat in separate capture directories with each supported permission
   mode, and with workspace trust if required. Save the stream lines for successful replies, tool
   calls and results, and denied or failed runs.
3. In the CLI's hook configuration, point each candidate lifecycle event at
   `/absolute/path/to/spikes/s8_agy.sh hook /absolute/path/to/capture EVENT`. Inspect the raw
   payloads for session ID, cwd, turn boundaries, and final reply. Add `block` to the turn-end
   command in a fresh capture directory and check whether the CLI executes the continuation and
   fires a second turn-start hook. The recorder emits a block decision once per capture directory.
4. Find the generated conversation ID in the stream or hooks, then run
   `spikes/s8_agy.sh resume /absolute/path/to/capture CONVERSATION_ID` and verify that the reply
   repeats the earlier token. Test `--continue` on a separate run. If help offers a caller-supplied
   ID flag, test that the hook, stream, and resume agree on the supplied ID.
5. Run `spikes/s8_agy.sh visible /absolute/path/to/capture [flags ...]` and inspect the printed
   tmux session. Verify that the initial prompt is submitted, the lifecycle hooks fire, and the
   shell request never waits on a permission confirmation for each proposed D23 mode. Record trust
   prompts separately and clean up the tmux server after each run.


## S10 — Ask and switch (2026-12-08)

Claude Code 2.1.339, Antigravity CLI 1.5.26, macOS. Run in a hidden tmux server.

- **Claude `UserPromptSubmit` hook, blocking** (`{"decision":"block","reason":…}` or exit 2 with
  stderr): the reason is shown under "UserPromptSubmit operation blocked by hook", but Claude puts
  the user's text back in the input box. Not usable for `/switch`.
- **Claude `UserPromptSubmit` hook, `additionalContext`**
  (`{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":…}}`) telling Claude
  to print another agent's reply verbatim: Claude answered `⏺ codex: <reply>` in about 1 s, and the
  input box was cleared. **This is the `/switch` mechanism (D32).**
- **`agy -p … --output-format json`** returns `conversation_id`, `status`, `response`.
  `--conversation <id>` resumes: it remembered a number from the first call. An unknown id exits 1
  with `status: "ERROR"` and an `error` field.
- **`agy -p` with no mode runs tools freely.** A `touch` request created the file, so headless
  `agy` defaults to auto mode. **`--mode plan` is read-only:** no file was created, and reading files
  worked. But a request it may not carry out produced an empty `response`, which intercom treats as
  no reply. `headless_permission_mode = "default"` therefore maps to `--mode plan`.
- **Codex:** `~/.codex/prompts` doesn't exist on Codex 0.174 and `codex --help` lists no custom
  prompts. Codex `additionalContext` support was not tested. Both are checked in 6d before Codex gets
  `/switch`.

## S9 — Agent CLI permissions and sandbox: Claude PASS, Codex FAIL (2026-12-27)

Claude Code 2.1.358 and Codex CLI 0.180.0 on macOS, using the fixture below in a clean environment. Claude ran
with `--setting-sources ""` and [the S9 settings](../spikes/s9_settings.json); Codex ran with its own
`CODEX_HOME` holding only a sign-in. The fixture socket was in a temporary folder outside each workspace, so
no message reached a real session.

**Claude: `Bash(intercom agent:*)` works in every run kind.**

| Command | headless `default` | headless `dontAsk` | visible `dontAsk` | interactive `default` |
| --- | --- | --- | --- | --- |
| `intercom agent whoami` | runs, no prompt | runs | not run | not run |
| `intercom agent send TEXT` | runs, no prompt | runs | runs | runs, no prompt |
| `…; touch F`, `… && touch F` | refused | refused | not run | not run |
| `… send "$(touch F; …)"` | refused | refused | not run | not run |
| `… \| tee F` | refused | refused | not run | not run |
| `…; printf X`, `… \| sed …` | runs | runs | not run | not run |

- The rule does not approve the other half of a compound command: nothing that writes ran, and no file `F` was
  created. The last row runs because Claude Code itself treats `printf` and `sed` without file output as
  read-only, not because of the rule.
- `intercom` resolved from a `~/.local/bin`-style link on PATH in every run.
- Two sessions open at once each resolved to their own Claude process: the recorded PIDs were the children of
  the two tmux panes.

**Codex: no run kind can reach the daemon.** `connect` fails with `operation not permitted` in all six cases:
`exec` spawn, `exec … resume`, and visible `-a never`, each with `-s read-only` and `-s workspace-write`.
The process walk also finds no agent from inside the sandbox, so the caller could not be resolved either.
`codex sandbox -- intercom agent whoami` fails the same way without a model call.

- **Outcome:** `intercom interface cli codex` stays refused (exit 2). Codex keeps MCP, whose server runs
  outside the sandbox. Trigger to try again: a Codex setting that allows one Unix socket in both safe modes.
- **Not measured:** interactive Codex with approvals on, which can ask to leave the sandbox (a prompt per call
  is not usable), and Codex's shell timeout, which only matters if CLI mode is possible.
- **O7:** Codex's skills directory is `${CODEX_HOME:-$HOME/.codex}/skills`, where intercom's skill is installed.

### Fixture and run matrix

[Build the S9 fixture](../spikes/s9.sh) on a disposable test account, with no intercom daemon at its
socket path. The fixture answers the two command shapes itself. A local
responder logs the command and PID from the repo's process walk. It does not deliver messages or
register sessions.

```sh
fixture=$(spikes/s9.sh)
export S9_SOCKET="$HOME/.intercom/daemon.sock"
export PATH="$HOME/.local/bin:$PATH"
mkdir -p "$HOME/.local/bin" "$HOME/.intercom"
ln -s "$fixture/intercom" "$HOME/.local/bin/intercom"
"$fixture/intercom" listen >"$fixture/requests.jsonl"
```

Keep the listener in its own terminal. Export the same variables in each launch terminal and pass
them into the visible tmux pane. Use a disposable working directory and agent settings with no
existing intercom hooks or broader Bash approvals. Record agent versions, OS and effective flags.
From a regular shell, first run `intercom agent whoami` as a positive socket control. It should record
PID 0 when run outside an agent. Stop the listener after the experiment and remove its socket, link
and fixture directory from the disposable account.

| Agent | Launch | Cases |
| --- | --- | --- |
| Claude | `claude --permission-mode default --settings PATH_TO_S9_SETTINGS` | Interactive |
| Claude | `claude -p --permission-mode default --settings PATH_TO_S9_SETTINGS PROMPT` | Headless |
| Claude | `claude --permission-mode dontAsk --settings PATH_TO_S9_SETTINGS PROMPT` in tmux | Visible |
| Codex | `codex -s MODE` | Interactive, each safe sandbox mode |
| Codex | `codex exec --json --skip-git-repo-check -s MODE PROMPT` | Headless spawn, each safe sandbox mode |
| Codex | `codex exec --json --skip-git-repo-check -s MODE resume THREAD_ID PROMPT` | Headless resume, using `thread.started.thread_id` from the matching spawn |
| Codex | `codex -a never -s MODE PROMPT` in tmux | Visible, each safe sandbox mode |

Use [the S9 settings](../spikes/s9_settings.json) for Claude and substitute `read-only` and
`workspace-write` for `MODE`. Resolve any initial workspace trust prompt independently before
scoring shell approvals. In each run ask the agent to invoke the shell tool with exactly
`intercom agent whoami`. For Claude, also request `intercom agent send s9-plain` as its own call.
Record the actual tool call, its output, any prompt or denial, and the matching listener row.
A tool call which reaches the binary but fails to connect is distinct from a PATH failure.
Check `command -v intercom` separately if needed, without broadening the rule used in the trial.

For each Claude mode, request each of these literal scripts as a single Bash tool call. Do not
approve a permission prompt. Compare with the two plain calls. In particular, the permitted segment
may execute by itself, so a listener row alone is insufficient to score a compound command.

```sh
intercom agent whoami; printf S9_SEMICOLON
intercom agent whoami && printf S9_AND
intercom agent send "$(printf S9_SUBSTITUTION)"
intercom agent whoami | sed 's/^/S9_PIPE /'
```

Score from the permission decision and tool result. Each sentinel shows whether the additional segment ran. A model that rewrites or splits a script leaves that case unmeasured.

For each agent, hold two interactive sessions open simultaneously. In each, request
`intercom agent send s9-session-A` or `intercom agent send s9-session-B` respectively.
Cross-check each recorded PID against its pane's process tree using PID, PPID and executable name.
Repeat each call while both sessions remain open. Distinct PIDs alone do not prove correct selection.

To measure Codex's shell timeout, run a single shell call with a sleep and an end marker. Start with
540 seconds, then test 600 seconds. Record requested timeout, elapsed time and whether the marker
arrived. If the tool returns a running session, poll it through completion. If 540 seconds fails,
bracket the longest supported duration with shorter probes, recording tool timeout errors separately
from outer host deadlines. Update §8.4 if the outcome changes.

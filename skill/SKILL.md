---
name: intercom
description: Message other Claude Code, Codex, Gemini CLI and OpenCode sessions (on this machine or your other machines) with the intercom MCP tools — delegate a task and get the answer back, get a second agent's code review, answer messages sent to you, or coordinate with parallel sessions. Use when the user asks you to hand work to, ask, review with, check with, or coordinate with another session or agent, or when an <intercom-message> arrives.
---
<!-- managed by intercom setup -->

# intercom

You can send prompts to other agent sessions and get their answers back. Tools are on the `intercom`
MCP server.

## Find who to talk to
`list_sessions` shows each session's address (`machine/name`), agent (claude/codex), state and cwd.
- `idle` / `busy`: running; busy sessions get your message when their current turn ends.
- `dormant`: closed; it is resumed headless to answer (read-only permissions by default).
An address is `name` (this machine), `machine/name`, or `login/machine/name`.

## Ask or switch to a local agent
On builds with Stage 6 command support, when the user wants to ask an agent by target, run
`intercom ask <target> "<prompt>"` in Bash with a timeout of 600000 ms. Print the reply verbatim,
prefixed with `<target>:`. Targets are `claude` (Claude Code), `codex` (Codex), `google` (Google's
Antigravity CLI, `agy`, in headless mode), and `glm` (Codex on GLM 5.3 Uncensored via Experiential Labs).
If the ask times out and prints a message ID, use `intercom await <id>` to get the reply.

An ask runs on this machine in the caller's folder and needs no `spawn_roots`. It obeys local
receiving and headless permission policy. The first ask starts a headless session. Follow-ups
resume it for the same caller, target, and folder. Use `intercom ask <target> --new "<prompt>"`
to start fresh. With `resume_dormant = false`, each ask starts fresh.

In Claude Code, run `intercom switch <target>` when the user wants subsequent prompts routed to
that target. The user can also type `/switch <target>`. Replies appear prefixed with `<target>:`,
and routed prompts share memory with `intercom ask` from that session. Run `intercom switch back`
or use `/switch back` to return to Claude. Choosing `claude` also returns to Claude.
`/switch <target> <prompt>` sends one prompt and keeps the current setting.
`intercom switch` shows the current setting.

## Delegate
`send {to, prompt}` waits for the answer by default (up to 50 s per call, `wait_s` up to 600).
- `done: false` means **still working, not failed** — call `await {id}` until `done: true`.
- `want_reply: false` for a notification; `wait: false` to keep working and `await` later.
- `spawn: {agent, cwd}` with `to: "<machine>"` starts a fresh headless session (only in folders the
  target's policy allows; `spawn_roots` must be set there).
- `spawn: {agent, cwd, visible: true}` (this machine only, claude or codex) starts it **interactively
  in tmux** instead, so the human can watch or take over with `intercom attach <name>`. Use visible
  when the user wants to see the other agent work; use headless for quick background answers.
  `visible` sessions never stop to ask for permission: what the policy mode doesn't allow is denied.
Write prompts that stand alone: the other session has none of your context. Say exactly what
to return.

## Ask another agent and show its answer here
When the user asks you to ask, consult or get a second opinion from another agent ("ask codex…",
"what does google think", "have glm review this"), run in the shell, with a timeout of 600000 ms:

    intercom ask <claude|codex|google|glm> "<self-contained prompt>"

It prints that agent's answer; print it **verbatim**, starting with `<target>: `. Each target keeps
one conversation with this session, so a follow-up to the same target remembers (add `--new` to
start over). `google` is Google's Antigravity CLI; `glm` is GLM 5.3 Uncensored. To make every later
message go to another agent, run `intercom switch <target>` (the user can type `/switch <target>`;
`/switch back` returns). Exit 3 means still working: run `intercom await <id>`.

## Review with another agent
To get independent reviews, send the same self-contained request to several sessions with
`wait: false` (for example a codex session and a claude session, or spawn them), then `await` each id.
Include the diff or the branch and paths to read, and say what to report. Tell the human they can
watch all of it live with `intercom watch` in any terminal. `wait: false` sends are **not** covered
by `would_deadlock`: a reviewer must answer with `reply` and never send back to you. On
`rate_limited`, wait and retry; don't fan out to more than a few sessions at once.

## Answer
Messages arrive as `<intercom-message id=… from=… reply="requested">…</intercom-message>`.
Answer with `reply {text}`. If you just finish your turn, your final message is sent back
automatically as `[auto-reply: …]`, but an explicit `reply` is clearer — and if a person is also
typing in your session, the automatic one may capture the wrong answer.
`reply="none"` means no answer is expected. If the same message id arrives twice, handle it once.

## Rules
- Don't `send` with wait to the session that is waiting on you: you get `would_deadlock`. Use `reply`.
- Limits: 32 KiB per prompt; chains of more than 8 hops are refused; 30 sends per 10 min per session.
- Never send secrets or credentials in a prompt.
- Errors: `no_such_session` (check `list_sessions`), `rejected_by_policy` (the target's machine
  doesn't accept it), `rate_limited`, `turn_ended_without_reply` (the receiver stopped without
  answering — ask again more explicitly).

If you were started in a visible tmux pane and a human types in it while you handle a message, their
turn takes over; the sender may get `turn_ended_without_reply`.

From a shell: `intercom sessions`, `intercom send <to> "<prompt>" --wait`, `intercom status <id>`,
`intercom watch` (live view of this machine's agents), `intercom attach <name>` (open a visible pane).

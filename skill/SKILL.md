---
name: intercom
description: Message other Claude Code and Codex sessions (on this machine or your other machines) with the intercom MCP tools — delegate a task and get the answer back, answer messages sent to you, or coordinate with parallel sessions. Use when the user asks you to hand work to, ask, check with, or coordinate with another session or agent, or when an <intercom-message> arrives.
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

## Delegate
`send {to, prompt}` waits for the answer by default (up to 50 s per call, `wait_s` up to 600).
- `done: false` means **still working, not failed** — call `await {id}` until `done: true`.
- `want_reply: false` for a notification; `wait: false` to keep working and `await` later.
- `spawn: {agent, cwd}` with `to: "<machine>"` starts a fresh headless session in a folder allowed
  by the target's `spawn_roots`. Choose headless for unattended work that can run with the
  receiving machine's headless permission policy.
- When visible spawn is available, choose it when the human needs to observe or interact with the
  agent in a terminal. Tell them to use `intercom watch` to follow activity or
  `intercom attach <name>` to interact with the session on the machine hosting it. Explain the
  permission implication before spawning: a visible session runs with the agent's interactive
  permissions.
Write prompts that stand alone: the other session has none of your context. Say exactly what
to return.

## Parallel reviews

Use `send` with `wait: false` and leave replies enabled. Send to each reviewer before calling
`await {id}` for each message. Reviewers must answer with `reply` and must never `send` back to
the requester. Sends with `wait: false` are outside the `would_deadlock` check, so a callback can
leave both sessions waiting.

## Answer
Messages arrive as `<intercom-message id=… from=… reply="requested">…</intercom-message>`.
Answer with `reply {text}`. If you just finish your turn, your final message is sent back
automatically as `[auto-reply: …]`, but an explicit `reply` is clearer — and if a person is also
typing in your session, the automatic one may capture the wrong answer.
`reply="none"` means no answer is expected. If the same message id arrives twice, handle it once.

## Rules
- Don't `send` with wait to the session that is waiting on you: you get `would_deadlock`. Use `reply`.
- Limits: 32 KiB per prompt; chains of more than 8 hops are refused; 30 sends per 10 min per session.
- On `rate_limited`, back off before retrying. Avoid immediate retries or switching sessions to
  get around the limit.
- Never send secrets or credentials in a prompt.
- Errors: `no_such_session` (check `list_sessions`), `rejected_by_policy` (the target's machine
  doesn't accept it), `rate_limited`, `turn_ended_without_reply` (the receiver stopped without
  answering — ask again more explicitly).

From a shell: `intercom sessions`, `intercom send <to> "<prompt>" --wait`, `intercom status <id>`.

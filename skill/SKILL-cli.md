---
name: intercom
description: Message other agent sessions with intercom shell commands. Use to delegate, request reviews, coordinate parallel sessions, or answer an intercom message.
---
<!-- managed by intercom setup -->

# intercom

Run the commands below in the shell. Give each shell call that waits a timeout of 600000 ms in Claude Bash.

## Find an agent

`intercom agent sessions --agent claude` lists session addresses, agents, states and working directories.
Use `name` on this machine, `machine/name`, or `login/machine/name`.
Idle or busy sessions can receive messages between turns. Dormant sessions can resume headless.

## Send and wait

Run `intercom agent send <to> "<prompt>" --agent claude --wait-s 540`.
If it exits 3, take the message ID from its JSON and run
`intercom agent await <id> --agent claude --wait-s 540` until it finishes.
Use `--no-reply` for notifications or `--no-wait` to send now and await later.
For independent reviews, send the same self-contained request with `--no-wait` to each reviewer,
then await each result. Ask reviewers to reply to the request directly.

To start a fresh session, use `--spawn-agent <agent> --spawn-cwd <absolute-path>` and address the
destination machine. The destination policy must allow the working directory.
Add `--visible` for an interactive Claude or Codex session in tmux on this machine. The human can
watch with `intercom attach <name>` or follow events with `intercom watch`.

When asked to consult another agent via ask, run
`intercom ask <claude|codex|google|glm> "<self-contained prompt>"` and print the response verbatim
with the target name. Follow-ups keep their conversation unless you pass `--new`. Use
`intercom switch <target>` to keep forwarding prompts and `intercom switch back` to return.

## Reply

An incoming request is wrapped in an `<intercom-message>` block. For `reply="requested"`, run
`intercom agent reply "<answer>" --agent claude --id <message-id>`. Use `-` in place of the answer
to read stdin. Ending your turn also sends its final message back. For `reply="none"`, no reply is
expected. Handle each message ID once.

`intercom agent inbox --agent claude` lists your own inbox.
`intercom agent whoami --agent claude` shows your address.
`intercom agent name <new> --agent claude` renames your session.

## Rules

- Send self-contained prompts and say what should be returned. Never send secrets or credentials.
- Use reply to answer a session waiting for you. Sending back with wait can fail with `would_deadlock`.
- Limits are 32 KiB per prompt, eight hops and 30 sends per session per 10 minutes.
- For `no_such_session`, list sessions again. For `rejected_by_policy`, the target's policy blocked
  the request. On `rate_limited`, wait before retrying. For `turn_ended_without_reply`, ask again
  more explicitly. A human typing in a visible pane can take over the turn.

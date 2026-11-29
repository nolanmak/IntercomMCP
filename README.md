# IntercomMCP

Let Claude Code and Codex sessions send prompts to each other — across terminals, machines and (later) people — and wait for the answer.

```
intercom send legion/jarvis-fix "rebase onto main and run the tests" --wait
```

- One Go binary per machine: background daemon, CLI, agent hooks and a stdio MCP server.
- A small Cloudflare Workers + Durable Objects hub that every machine dials out to. No inbound ports, no VPN.
- Works with sessions you are watching (the message arrives between turns) and closed sessions (resumed headless).

**Status:** design phase. The specification is in [`docs/spec.md`](docs/spec.md); nothing is built yet.

## Security, in plain words

Anything that can send prompts into your agent sessions can effectively run code on your machines. In v1, whoever operates the hub you sign in to can do that, and the hub sees message text while delivering it. Self-host the hub (one `wrangler deploy`) if that is not acceptable. Details: spec §10.

## License

MIT

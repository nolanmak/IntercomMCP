# Self-hosting the hub

The hub is a Cloudflare Worker with two SQLite-backed Durable Objects. You need a Cloudflare account with
Workers enabled (check Cloudflare's current plan limits for Durable Objects) and a GitHub OAuth App for sign-in.

## 1. GitHub OAuth App

GitHub → Settings → Developer settings → OAuth Apps → New OAuth App.

- Homepage URL: your hub URL (e.g. `https://intercom.example.com`).
- Authorization callback URL: anything on your domain (device flow doesn't use it, but GitHub requires one).
- After creating it, tick **Enable Device Flow**.
- Copy the **Client ID**. No client secret is needed.

## 2. Deploy

```sh
git clone https://github.com/nolanmak/IntercomMCP && cd IntercomMCP/hub
npm ci --legacy-peer-deps
npx wrangler login
```

Edit `wrangler.toml`:

```toml
[vars]
GITHUB_CLIENT_ID = "Iv1.xxxxxxxx"   # optional: enables `intercom login` device flow
MIN_CLIENT_VERSION = "0.0.0"
```

Deploy, then **immediately** restrict sign-in (unset = anyone with a GitHub account). It's a secret so a
later `wrangler deploy` can't reset it:

```sh
npx wrangler deploy
gh api user -q .id | npx wrangler secret put ALLOWED_GITHUB_IDS   # comma-separate several ids
```

Without an OAuth App, sign in with an existing GitHub token: `intercom login --hub <url> --github-token "$(gh auth token)"`.

Optionally add a custom domain to the Worker in the Cloudflare dashboard.

## 3. Point machines at it

```sh
intercom login --hub https://intercom-hub.<you>.workers.dev
```

A device token is tied to the hub it came from; switching hubs requires signing in again.

## Operating notes

- **Removing someone:** take their id out of `ALLOWED_GITHUB_IDS` and redeploy. Their devices are refused on
  the next connection (redeploying drops current connections).
- **Data:** message bodies are deleted once the receiving machine has them, or when they expire (default 24 h,
  max 7 days). Routing metadata (ids, sender, recipient, status, times — no text) is kept 7 days.
- **Health:** `GET /v1/healthz`.
- **Local testing:** `npx wrangler dev`, and `test/e2e/hub.sh` from the repo root runs two daemons against it
  with a fake GitHub.

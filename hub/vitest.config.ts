import { defineConfig } from "vitest/config";
import { cloudflareTest } from "@cloudflare/vitest-plugin";

// Fake GitHub: the token "gh-<id>-<login>" is user <id> named <login>.
function fakeGitHub(req: Request): Response {
  const m = (req.headers.get("authorization") ?? "").match(/^Bearer gh-(\d+)-([a-z0-9-]+)$/);
  if (!m) return new Response("bad credentials", { status: 401 });
  return Response.json({ id: Number(m[1]), login: m[2] });
}

export default defineConfig({
  plugins: [
    cloudflareTest({
      wrangler: { configPath: "./wrangler.toml" },
      miniflare: {
        bindings: { GITHUB_API: "http://github.test", GITHUB_CLIENT_ID: "test-client", ALLOWED_GITHUB_IDS: "" },
        outboundService: fakeGitHub,
      },
    }),
  ],
});

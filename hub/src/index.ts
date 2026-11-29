// IntercomMCP hub (spec §9): authenticates devices and routes messages
// between a user's devices. One UserHub Durable Object per user holds that
// user's devices, synced sessions, stored messages and sockets.
import { Directory } from "./directory";
import { UserHub } from "./userhub";
import { parseToken, json, errorResponse } from "./util";

export { Directory, UserHub };

export interface Env {
  USER_HUB: DurableObjectNamespace<UserHub>;
  DIRECTORY: DurableObjectNamespace<Directory>;
  GITHUB_CLIENT_ID: string;
  ALLOWED_GITHUB_IDS?: string;
  MIN_CLIENT_VERSION?: string;
  GITHUB_API?: string; // override for tests
}

export function allowed(env: Env, userId: number): boolean {
  const list = (env.ALLOWED_GITHUB_IDS ?? "").split(",").map((s) => s.trim()).filter(Boolean);
  return list.length === 0 || list.includes(String(userId));
}

function userHub(env: Env, userId: number) {
  return env.USER_HUB.get(env.USER_HUB.idFromName(String(userId)));
}

export default {
  async fetch(req: Request, env: Env): Promise<Response> {
    const url = new URL(req.url);
    const path = url.pathname;
    try {
      if (path === "/v1/healthz") return json({ ok: true });
      if (path === "/v1/auth/config" && req.method === "GET") {
        return json({ github_client_id: env.GITHUB_CLIENT_ID ?? "", min_client_version: env.MIN_CLIENT_VERSION ?? "0.0.0" });
      }
      if (path === "/v1/auth/exchange" && req.method === "POST") return exchange(req, env);

      // Everything else needs a device token; its user id routes to the DO.
      const tok = parseToken(req.headers.get("authorization"));
      if (!tok) return errorResponse(401, "unauthorized", "missing or malformed device token");
      if (!allowed(env, tok.userId)) return errorResponse(403, "not_allowed", "this account is not allowed on this hub");
      const stub = userHub(env, tok.userId);
      return stub.fetch(req);
    } catch (e) {
      return errorResponse(500, "internal", String(e));
    }
  },
};

// exchange verifies a GitHub token from the device flow and issues a device
// token (§10.4). The GitHub token is used once and discarded.
async function exchange(req: Request, env: Env): Promise<Response> {
  const body = (await req.json().catch(() => ({}))) as {
    github_token?: string;
    machine?: string;
    device_id?: string;
  };
  if (!body.github_token || !body.machine) return errorResponse(400, "bad_request", "github_token and machine are required");
  const api = env.GITHUB_API ?? "https://api.github.com";
  const gh = await fetch(`${api}/user`, {
    headers: { authorization: `Bearer ${body.github_token}`, "user-agent": "intercom-hub", accept: "application/vnd.github+json" },
  });
  if (!gh.ok) return errorResponse(401, "github_auth_failed", `GitHub rejected the token (${gh.status})`);
  const user = (await gh.json()) as { id: number; login: string };
  if (!user?.id || !user?.login) return errorResponse(401, "github_auth_failed", "GitHub returned no user");
  if (!allowed(env, user.id)) return errorResponse(403, "not_allowed", "this account is not allowed on this hub");
  const login = user.login.toLowerCase();

  const dir = env.DIRECTORY.get(env.DIRECTORY.idFromName("directory"));
  await dir.setLogin(login, user.id);

  const hub = userHub(env, user.id);
  const res = await hub.registerDevice(user.id, login, body.machine, body.device_id ?? "");
  if ("error" in res) return errorResponse(409, res.error, res.message);
  return json(res);
}

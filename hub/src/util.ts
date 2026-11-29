export function json(v: unknown, status = 200): Response {
  return new Response(JSON.stringify(v), { status, headers: { "content-type": "application/json" } });
}

export function errorResponse(status: number, code: string, message: string): Response {
  return json({ error: code, message }, status);
}

export interface Token {
  userId: number;
  deviceId: string;
  secret: string;
}

// parseToken parses "Bearer ic1.<user_id>.<device_id>.<secret>" (§10.4).
export function parseToken(header: string | null): Token | null {
  if (!header?.startsWith("Bearer ")) return null;
  const parts = header.slice(7).trim().split(".");
  if (parts.length !== 4 || parts[0] !== "ic1") return null;
  const userId = Number(parts[1]);
  if (!Number.isSafeInteger(userId) || userId <= 0) return null;
  if (!/^[0-9A-Z]{26}$/.test(parts[2]) || parts[3].length < 32) return null;
  return { userId, deviceId: parts[2], secret: parts[3] };
}

export async function sha256(s: string): Promise<string> {
  const d = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(s));
  return [...new Uint8Array(d)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

export function randomSecret(): string {
  const b = new Uint8Array(32);
  crypto.getRandomValues(b);
  return btoa(String.fromCharCode(...b)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

const ULID_CHARS = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";

export function ulid(now = Date.now()): string {
  let t = now;
  let time = "";
  for (let i = 0; i < 10; i++) {
    time = ULID_CHARS[t % 32] + time;
    t = Math.floor(t / 32);
  }
  const r = new Uint8Array(16);
  crypto.getRandomValues(r);
  let rand = "";
  for (let i = 0; i < 16; i++) rand += ULID_CHARS[r[i] % 32];
  return time + rand;
}

export function timingSafeEqual(a: string, b: string): boolean {
  if (a.length !== b.length) return false;
  let r = 0;
  for (let i = 0; i < a.length; i++) r |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return r === 0;
}

export const NAME_RE = /^[a-z0-9][a-z0-9-]{0,39}$/;

// Frame validation mirroring protocol/schema.json (spec D16). Types come from
// the generated protocol.gen.ts; the Go side has the same rules in
// internal/protocol/validate.go, and both run the shared fixtures.
import type { IntercomFrame } from "./protocol.gen";

export type { IntercomFrame };

const FRAME_TYPES = new Set(["hello", "welcome", "sessions_sync", "sessions_query", "sessions_view", "envelope", "ack", "status", "error", "revoked", "ping", "pong"]);
const STATUSES = new Set(["created", "sent", "stored_at_hub", "at_device", "delivered", "replied", "failed", "expired"]);
const MSG_ID = /^msg_[0-9A-Z]{26}$/;
const SPAWN_AGENTS = new Set(["claude", "codex", "gemini", "opencode"]);

export function validateFrame(f: any): string | null {
  if (!f || typeof f !== "object" || !FRAME_TYPES.has(f.t)) return `unknown frame type ${f?.t}`;
  switch (f.t) {
    case "envelope": {
      const e = f.envelope;
      if (!e || typeof e !== "object") return "envelope frame without envelope";
      if (e.v !== 1) return "unsupported envelope version";
      if (!MSG_ID.test(e.id)) return "bad message id";
      if (e.kind !== "prompt" && e.kind !== "reply") return "bad kind";
      if (!Number.isInteger(e.ttl_s) || e.ttl_s < 60 || e.ttl_s > 604800) return "ttl_s out of range";
      if (typeof e.body !== "string" || new TextEncoder().encode(e.body).length > 32768) return "too_large";
      if (e.kind === "reply" && !e.in_reply_to) return "reply without in_reply_to";
      if (e.spawn != null && !SPAWN_AGENTS.has(e.spawn.agent)) return "bad spawn agent";
      return null;
    }
    case "ack":
      return f.id ? null : "ack without id";
    case "status":
      return f.id && STATUSES.has(f.status) ? null : "bad status frame";
    case "hello":
      return f.protocol_v && f.client_version ? null : "hello without protocol_v/client_version";
    case "error":
      return f.code ? null : "error without code";
  }
  return null;
}

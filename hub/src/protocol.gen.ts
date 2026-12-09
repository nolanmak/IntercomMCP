/* Generated from protocol/schema.json by `npm run gen:protocol`. Do not edit. */

/**
 * Hub WebSocket frames (spec §9.2) and the message envelope (§7.1). Source of truth for D16.
 */
export type IntercomFrame = {
  [k: string]: unknown;
} & {
  t:
    | "hello"
    | "welcome"
    | "sessions_sync"
    | "sessions_query"
    | "sessions_view"
    | "envelope"
    | "ack"
    | "status"
    | "error"
    | "revoked"
    | "ping"
    | "pong";
  protocol_v?: number;
  client_version?: string;
  device_id?: string;
  user_id?: number;
  login?: string;
  machine?: string;
  envelope?: Envelope;
  id?: string;
  status?: "created" | "sent" | "stored_at_hub" | "at_device" | "delivered" | "replied" | "failed" | "expired";
  failure?: Failure;
  spawned_address?: string;
  code?: string;
  message?: string;
  full?: boolean;
  upsert?: SessionInfo[];
  remove?: string[];
  sessions?: SessionInfo[];
  [k: string]: unknown;
};

export interface Envelope {
  v: 1;
  id: string;
  kind: "prompt" | "reply";
  from: Party;
  to: Party;
  in_reply_to?: string;
  thread: string;
  hops: number;
  want_reply: boolean;
  ttl_s: number;
  expires_at?: string;
  created_at: string;
  spawn?: Spawn;
  body: string;
  [k: string]: unknown;
}
export interface Party {
  user_id?: number;
  login?: string;
  machine?: string;
  session?: string;
  session_id?: string;
  [k: string]: unknown;
}
export interface Spawn {
  agent: "claude" | "codex" | "gemini" | "opencode";
  cwd: string;
  /**
   * Start the agent interactively in tmux (spec 7.9). Same-device only (D24). Absent means false.
   */
  visible?: boolean;
  /**
   * Run a codex or claude spawn on another model backend, e.g. glm (spec 7.9). Absent means the agent's default.
   */
  model?: string;
  [k: string]: unknown;
}
export interface Failure {
  reason: string;
  detail?: string;
  [k: string]: unknown;
}
export interface SessionInfo {
  login?: string;
  machine: string;
  name: string;
  session_id: string;
  agent: string;
  state: string;
  cwd?: string;
  adapters?: string[];
  last_activity?: string;
  device_online: boolean;
  [k: string]: unknown;
}

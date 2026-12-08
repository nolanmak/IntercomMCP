import { DurableObject } from "cloudflare:workers";
import type { Env } from "./index";
import { errorResponse, json, NAME_RE, parseToken, randomSecret, sha256, timingSafeEqual, ulid } from "./util";
import type { Spawn } from "./protocol.gen";
import { validateFrame } from "./protocol";

// Protocol shapes (spec §7.1, §9.2). Kept minimal: the hub only reads routing fields.
interface Party {
  user_id?: number;
  login?: string;
  machine?: string;
  session?: string;
  session_id?: string;
}
interface Envelope {
  v: number;
  id: string;
  kind: "prompt" | "reply";
  from: Party;
  to: Party;
  in_reply_to?: string;
  ttl_s: number;
  expires_at?: string;
  spawn?: Spawn | null;
  body: string;
  [k: string]: unknown;
}
interface Frame {
  t: string;
  [k: string]: unknown;
}
interface SessionInfo {
  machine: string;
  name: string;
  session_id: string;
  [k: string]: unknown;
}

const PROTOCOL_V = 1;
const MAX_BODY = 32 * 1024;
const USER_RATE = 600; // prompts per user per 10 min, cross-device (§7.7)
const METADATA_DAYS = 7;
const ONLINE_MS = 90_000;

export class UserHub extends DurableObject<Env> {
  sql: SqlStorage;

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    this.sql = ctx.storage.sql;
    this.sql.exec(`
      CREATE TABLE IF NOT EXISTS meta (k TEXT PRIMARY KEY, v TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS devices (
        device_id TEXT PRIMARY KEY, machine TEXT NOT NULL, token_hash TEXT NOT NULL,
        created INTEGER NOT NULL, connected_at INTEGER NOT NULL DEFAULT 0);
      CREATE TABLE IF NOT EXISTS sessions (
        device_id TEXT NOT NULL, session_id TEXT NOT NULL, name TEXT NOT NULL, data TEXT NOT NULL,
        PRIMARY KEY (device_id, session_id));
      CREATE TABLE IF NOT EXISTS messages (
        id TEXT PRIMARY KEY, from_device TEXT NOT NULL, to_device TEXT NOT NULL, kind TEXT NOT NULL,
        env TEXT NOT NULL, state TEXT NOT NULL, created INTEGER NOT NULL, expires INTEGER NOT NULL);
      CREATE INDEX IF NOT EXISTS messages_to ON messages(to_device, state);
      CREATE TABLE IF NOT EXISTS pending_status (
        seq INTEGER PRIMARY KEY AUTOINCREMENT, device_id TEXT NOT NULL, frame TEXT NOT NULL, created INTEGER NOT NULL);
    `);
    // Pings are answered without waking the DO (§9.2).
    ctx.setWebSocketAutoResponse(new WebSocketRequestResponsePair('{"t":"ping"}', '{"t":"pong"}'));
  }

  // ------------------------------------------------------------ meta

  private meta(k: string): string | null {
    const r = this.sql.exec(`SELECT v FROM meta WHERE k = ?`, k).toArray();
    return r.length ? String(r[0].v) : null;
  }
  private setMeta(k: string, v: string) {
    this.sql.exec(`INSERT INTO meta(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`, k, v);
  }
  private get userId(): number {
    return Number(this.meta("user_id") ?? 0);
  }
  private get login(): string {
    return this.meta("login") ?? "";
  }

  // ------------------------------------------------------------ devices

  async registerDevice(
    userId: number,
    login: string,
    machine: string,
    oldDeviceId: string,
  ): Promise<{ token: string; user_id: number; login: string; machine: string; device_id: string } | { error: string; message: string }> {
    this.setMeta("user_id", String(userId));
    this.setMeta("login", login);
    machine = machine.toLowerCase();
    if (!NAME_RE.test(machine)) return { error: "bad_machine", message: "machine name must match [a-z0-9][a-z0-9-]{0,39}" };
    const existing = oldDeviceId
      ? this.sql.exec(`SELECT device_id FROM devices WHERE device_id = ?`, oldDeviceId).toArray()
      : [];
    const deviceId = existing.length ? oldDeviceId : ulid();
    const clash = this.sql.exec(`SELECT device_id FROM devices WHERE machine = ? AND device_id != ?`, machine, deviceId).toArray();
    if (clash.length) return { error: "machine_taken", message: `another of your devices is already named ${machine}` };
    const secret = randomSecret();
    const hash = await sha256(secret);
    this.sql.exec(
      `INSERT INTO devices(device_id, machine, token_hash, created) VALUES(?, ?, ?, ?)
       ON CONFLICT(device_id) DO UPDATE SET machine = excluded.machine, token_hash = excluded.token_hash`,
      deviceId,
      machine,
      hash,
      Date.now(),
    );
    // A replaced token disconnects the old one.
    for (const ws of this.ctx.getWebSockets(deviceId)) ws.close(4001, "token replaced");
    return { token: `ic1.${userId}.${deviceId}.${secret}`, user_id: userId, login, machine, device_id: deviceId };
  }

  private async authenticate(req: Request): Promise<{ deviceId: string; machine: string } | null> {
    const tok = parseToken(req.headers.get("authorization"));
    if (!tok || tok.userId !== this.userId) return null;
    const rows = this.sql.exec(`SELECT machine, token_hash FROM devices WHERE device_id = ?`, tok.deviceId).toArray();
    if (!rows.length) return null;
    if (!timingSafeEqual(await sha256(tok.secret), String(rows[0].token_hash))) return null;
    return { deviceId: tok.deviceId, machine: String(rows[0].machine) };
  }

  private online(deviceId: string): boolean {
    const now = Date.now();
    for (const ws of this.ctx.getWebSockets(deviceId)) {
      const last = this.ctx.getWebSocketAutoResponseTimestamp(ws)?.getTime() ?? 0;
      const att = ws.deserializeAttachment() as { connectedAt?: number } | null;
      if (Math.max(last, att?.connectedAt ?? 0) >= now - ONLINE_MS) return true;
    }
    return false;
  }

  // ------------------------------------------------------------ HTTP

  async fetch(req: Request): Promise<Response> {
    const dev = await this.authenticate(req);
    if (!dev) return errorResponse(401, "unauthorized", "invalid or revoked device token");
    const url = new URL(req.url);
    if (url.pathname === "/v1/connect") {
      if (req.headers.get("upgrade") !== "websocket") return errorResponse(426, "upgrade_required", "expected a WebSocket upgrade");
      const pair = new WebSocketPair();
      const [client, server] = Object.values(pair);
      this.ctx.acceptWebSocket(server, [dev.deviceId]);
      server.serializeAttachment({ deviceId: dev.deviceId, connectedAt: Date.now(), hello: false });
      this.sql.exec(`UPDATE devices SET connected_at = ? WHERE device_id = ?`, Date.now(), dev.deviceId);
      return new Response(null, { status: 101, webSocket: client });
    }
    if (url.pathname === "/v1/devices" && req.method === "GET") {
      const devices = this.sql
        .exec(`SELECT device_id, machine FROM devices ORDER BY machine`)
        .toArray()
        .map((r) => ({ machine: r.machine, device_id: r.device_id, online: this.online(String(r.device_id)), current: r.device_id === dev.deviceId }));
      return json({ devices });
    }
    const m = url.pathname.match(/^\/v1\/devices\/([a-z0-9-]+)$/);
    if (m && req.method === "DELETE") {
      const rows = this.sql.exec(`SELECT device_id FROM devices WHERE machine = ?`, m[1]).toArray();
      if (!rows.length) return errorResponse(404, "no_such_device", "no device with that name");
      this.revoke(String(rows[0].device_id));
      return json({ ok: true });
    }
    return errorResponse(404, "not_found", "no such endpoint");
  }

  // revoke deletes a device, closes its sockets and fails its stored messages (§9.4).
  private revoke(deviceId: string) {
    for (const ws of this.ctx.getWebSockets(deviceId)) {
      try {
        ws.send(JSON.stringify({ t: "revoked" }));
      } catch {}
      ws.close(4003, "revoked");
    }
    for (const r of this.sql.exec(`SELECT id, from_device FROM messages WHERE to_device = ? AND state = 'stored'`, deviceId).toArray()) {
      this.sendStatus(String(r.from_device), { t: "status", id: r.id, status: "failed", failure: { reason: "device_revoked" } });
    }
    this.sql.exec(`UPDATE messages SET state = 'failed', env = '{}' WHERE to_device = ? AND state = 'stored'`, deviceId);
    this.sql.exec(`DELETE FROM sessions WHERE device_id = ?`, deviceId);
    this.sql.exec(`DELETE FROM pending_status WHERE device_id = ?`, deviceId);
    this.sql.exec(`DELETE FROM devices WHERE device_id = ?`, deviceId);
  }

  // ------------------------------------------------------------ WebSocket

  private send(deviceId: string, frame: Frame): boolean {
    let sent = false;
    for (const ws of this.ctx.getWebSockets(deviceId)) {
      const att = ws.deserializeAttachment() as { hello?: boolean } | null;
      if (!att?.hello) continue;
      try {
        ws.send(JSON.stringify(frame));
        sent = true;
      } catch {}
    }
    return sent;
  }

  // sendStatus delivers a status frame, storing it if the device is offline (§9.3 step 7).
  private sendStatus(deviceId: string, frame: Frame) {
    if (!this.send(deviceId, frame)) {
      this.sql.exec(`INSERT INTO pending_status(device_id, frame, created) VALUES(?, ?, ?)`, deviceId, JSON.stringify(frame), Date.now());
    }
  }

  private fail(ws: WebSocket, deviceId: string, id: string, reason: string, detail?: string) {
    this.sendStatus(deviceId, { t: "status", id, status: "failed", failure: { reason, ...(detail ? { detail } : {}) } });
  }

  async webSocketMessage(ws: WebSocket, data: string | ArrayBuffer) {
    const att = ws.deserializeAttachment() as { deviceId: string; connectedAt: number; hello: boolean };
    const deviceId = att.deviceId;
    let f: Frame;
    try {
      f = JSON.parse(typeof data === "string" ? data : new TextDecoder().decode(data));
    } catch {
      ws.send(JSON.stringify({ t: "error", code: "bad_frame", message: "invalid JSON" }));
      return;
    }
    const invalid = validateFrame(f);
    if (invalid) {
      ws.send(JSON.stringify({ t: "error", code: "bad_frame", message: invalid, ...(typeof f.id === "string" ? { id: f.id } : {}) }));
      return;
    }
    const dev = this.sql.exec(`SELECT machine FROM devices WHERE device_id = ?`, deviceId).toArray();
    if (!dev.length) {
      ws.send(JSON.stringify({ t: "revoked" }));
      ws.close(4003, "revoked");
      return;
    }
    const machine = String(dev[0].machine);

    if (f.t === "hello") {
      if (f.protocol_v !== PROTOCOL_V) {
        ws.send(JSON.stringify({ t: "error", code: "bad_protocol", message: `hub speaks protocol ${PROTOCOL_V}` }));
        ws.close(4002, "bad protocol");
        return;
      }
      if (versionLess(String(f.client_version ?? "0.0.0"), this.env.MIN_CLIENT_VERSION ?? "0.0.0")) {
        ws.send(JSON.stringify({ t: "error", code: "outdated", message: `minimum client version is ${this.env.MIN_CLIENT_VERSION}` }));
        ws.close(4004, "outdated");
        return;
      }
      att.hello = true;
      ws.serializeAttachment(att);
      ws.send(JSON.stringify({ t: "welcome", user_id: this.userId, login: this.login, machine, device_id: deviceId }));
      this.replay(deviceId);
      return;
    }
    if (!att.hello) {
      ws.send(JSON.stringify({ t: "error", code: "hello_required", message: "send hello first" }));
      return;
    }
    switch (f.t) {
      case "sessions_sync":
        this.syncSessions(deviceId, machine, f);
        return;
      case "sessions_query":
        ws.send(JSON.stringify({ t: "sessions_view", sessions: this.sessionsView() }));
        return;
      case "envelope":
        await this.route(ws, deviceId, machine, f.envelope as Envelope);
        return;
      case "ack":
        this.targetAck(deviceId, String(f.id));
        return;
      case "status":
        this.relayStatus(deviceId, f);
        return;
    }
    ws.send(JSON.stringify({ t: "error", code: "bad_frame", message: `unknown frame type ${f.t}` }));
  }

  async webSocketClose(ws: WebSocket, code: number) {
    try {
      ws.close(code, "closing");
    } catch {}
  }

  private syncSessions(deviceId: string, machine: string, f: Frame) {
    if (f.full) this.sql.exec(`DELETE FROM sessions WHERE device_id = ?`, deviceId);
    for (const s of (f.upsert as SessionInfo[] | undefined) ?? []) {
      const data = { ...s, machine, login: this.login };
      this.sql.exec(
        `INSERT INTO sessions(device_id, session_id, name, data) VALUES(?, ?, ?, ?)
         ON CONFLICT(device_id, session_id) DO UPDATE SET name = excluded.name, data = excluded.data`,
        deviceId,
        s.session_id,
        s.name,
        JSON.stringify(data),
      );
    }
    for (const id of (f.remove as string[] | undefined) ?? []) {
      this.sql.exec(`DELETE FROM sessions WHERE device_id = ? AND session_id = ?`, deviceId, id);
    }
  }

  private sessionsView(): SessionInfo[] {
    const out: SessionInfo[] = [];
    for (const r of this.sql.exec(`SELECT s.device_id, s.data, d.machine FROM sessions s JOIN devices d USING(device_id) ORDER BY d.machine, s.name`).toArray()) {
      const s = JSON.parse(String(r.data)) as SessionInfo;
      s.machine = String(r.machine);
      s.device_online = this.online(String(r.device_id));
      out.push(s);
    }
    return out;
  }

  // authorizeRecipient is the single cross-user check (§9.3 step 2); v2 replaces its body.
  private authorizeRecipient(toUserId: number | null): boolean {
    return toUserId === this.userId;
  }

  private async route(ws: WebSocket, fromDevice: string, fromMachine: string, env: Envelope) {
    if (!env || typeof env.id !== "string" || !env.id.startsWith("msg_")) {
      ws.send(JSON.stringify({ t: "error", code: "bad_envelope", message: "missing envelope id" }));
      return;
    }
    // 1. Dedup: re-ack duplicates (D18).
    if (this.sql.exec(`SELECT 1 FROM messages WHERE id = ?`, env.id).toArray().length) {
      ws.send(JSON.stringify({ t: "ack", id: env.id }));
      return;
    }
    if (env.v !== PROTOCOL_V) {
      ws.send(JSON.stringify({ t: "error", code: "bad_protocol", message: "unsupported envelope version", id: env.id }));
      return;
    }
    // 2. The hub vouches for the sender (§7.1).
    env.from = { ...env.from, user_id: this.userId, login: this.login, machine: fromMachine };
    const record = (state: string, toDevice: string, expires: number) =>
      this.sql.exec(
        `INSERT INTO messages(id, from_device, to_device, kind, env, state, created, expires) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
        env.id,
        fromDevice,
        toDevice,
        env.kind,
        state === "stored" ? JSON.stringify(env) : "{}",
        state,
        Date.now(),
        expires,
      );
    const reject = (reason: string, detail?: string) => {
      record("failed", "", Date.now());
      ws.send(JSON.stringify({ t: "ack", id: env.id }));
      this.fail(ws, fromDevice, env.id, reason, detail);
    };

    const toLogin = (env.to?.login ?? this.login).toLowerCase();
    let toUser: number | null = this.userId;
    if (toLogin !== this.login) {
      const dir = this.env.DIRECTORY.get(this.env.DIRECTORY.idFromName("directory"));
      toUser = await dir.resolve(toLogin);
    }
    if (!this.authorizeRecipient(toUser)) return reject("rejected_cross_user", "v1 only delivers between your own devices");
    env.to = { ...env.to, user_id: this.userId, login: this.login };

    // 3. Resolve the device, then (prompts only) the session.
    const dev = this.sql.exec(`SELECT device_id FROM devices WHERE machine = ?`, String(env.to.machine ?? "")).toArray();
    if (!dev.length) return reject("no_such_session", `no device named ${env.to.machine}`);
    const toDevice = String(dev[0].device_id);
    if (env.kind === "prompt" && !env.spawn) {
      const ref = String(env.to.session ?? "");
      let rows = env.to.session_id
        ? this.sql.exec(`SELECT session_id, name FROM sessions WHERE device_id = ? AND session_id = ?`, toDevice, env.to.session_id).toArray()
        : [];
      if (!rows.length && ref.startsWith("@")) {
        const hex = ref.slice(1);
        rows = this.sql
          .exec(`SELECT session_id, name FROM sessions WHERE device_id = ?`, toDevice)
          .toArray()
          .filter((r) => String(r.session_id).toLowerCase().replace(/-/g, "").startsWith(hex));
        if (rows.length > 1) return reject("ambiguous_session");
      } else if (!rows.length) {
        rows = this.sql.exec(`SELECT session_id, name FROM sessions WHERE device_id = ? AND name = ?`, toDevice, ref).toArray();
      }
      if (!rows.length) return reject("no_such_session");
      env.to.session_id = String(rows[0].session_id);
      env.to.session = String(rows[0].name);
    }

    // 4. Limits.
    if ((env.body ?? "").length > MAX_BODY) return reject("too_large");
    if (env.kind === "prompt") {
      const n = Number(
        this.sql.exec(`SELECT COUNT(*) AS n FROM messages WHERE kind = 'prompt' AND created >= ?`, Date.now() - 600_000).one().n,
      );
      if (n >= USER_RATE) return reject("rate_limited", "user");
    }

    // 5. Store, ack, schedule expiry, forward.
    const ttl = Math.min(Math.max(Number(env.ttl_s) || 86400, 60), 604800);
    const expires = Date.now() + ttl * 1000;
    env.expires_at = new Date(expires).toISOString().replace(/\.\d{3}Z$/, "Z");
    record("stored", toDevice, expires);
    ws.send(JSON.stringify({ t: "ack", id: env.id }));
    await this.scheduleAlarm(expires);
    this.send(toDevice, { t: "envelope", envelope: env });
  }

  // targetAck: the recipient device committed the message (D14).
  private targetAck(deviceId: string, id: string) {
    const r = this.sql.exec(`SELECT from_device, kind, state FROM messages WHERE id = ? AND to_device = ?`, id, deviceId).toArray();
    if (!r.length || r[0].state !== "stored") return;
    this.sql.exec(`UPDATE messages SET state = 'at_device', env = '{}' WHERE id = ?`, id);
    if (r[0].kind === "prompt") this.sendStatus(String(r[0].from_device), { t: "status", id, status: "at_device" });
  }

  // relayStatus forwards a receiver's status frame to the message's sender device.
  private relayStatus(fromDevice: string, f: Frame) {
    const r = this.sql.exec(`SELECT from_device, to_device FROM messages WHERE id = ?`, String(f.id)).toArray();
    if (!r.length || String(r[0].to_device) !== fromDevice) return;
    const frame: Frame = { t: "status", id: f.id, status: f.status };
    if (f.failure) frame.failure = f.failure;
    if (f.spawned_address) frame.spawned_address = f.spawned_address;
    this.sendStatus(String(r[0].from_device), frame);
  }

  // replay sends stored status frames and envelopes to a reconnected device.
  private replay(deviceId: string) {
    for (const r of this.sql.exec(`SELECT seq, frame FROM pending_status WHERE device_id = ? ORDER BY seq`, deviceId).toArray()) {
      if (this.send(deviceId, JSON.parse(String(r.frame)))) this.sql.exec(`DELETE FROM pending_status WHERE seq = ?`, r.seq);
    }
    for (const r of this.sql.exec(`SELECT env FROM messages WHERE to_device = ? AND state = 'stored' ORDER BY created, id`, deviceId).toArray()) {
      this.send(deviceId, { t: "envelope", envelope: JSON.parse(String(r.env)) });
    }
  }

  private async scheduleAlarm(at: number) {
    const cur = await this.ctx.storage.getAlarm();
    if (cur === null || at < cur) await this.ctx.storage.setAlarm(at);
  }

  // alarm expires stored messages and purges old metadata (D14).
  async alarm() {
    const now = Date.now();
    for (const r of this.sql.exec(`SELECT id, from_device, kind FROM messages WHERE state = 'stored' AND expires <= ?`, now).toArray()) {
      this.sql.exec(`UPDATE messages SET state = 'expired', env = '{}' WHERE id = ?`, r.id);
      if (r.kind === "prompt") this.sendStatus(String(r.from_device), { t: "status", id: r.id, status: "expired" });
    }
    const cutoff = now - METADATA_DAYS * 86400_000;
    this.sql.exec(`DELETE FROM messages WHERE state != 'stored' AND created < ?`, cutoff);
    this.sql.exec(`DELETE FROM pending_status WHERE created < ?`, cutoff);
    const next = this.sql.exec(`SELECT MIN(expires) AS e FROM messages WHERE state = 'stored'`).one().e as number | null;
    const purge = now + 86400_000;
    await this.ctx.storage.setAlarm(next ? Math.min(Number(next), purge) : purge);
  }
}

function versionLess(a: string, b: string): boolean {
  const pa = a.replace(/^v/, "").split(/[.-]/).map((x) => parseInt(x, 10) || 0);
  const pb = b.replace(/^v/, "").split(/[.-]/).map((x) => parseInt(x, 10) || 0);
  for (let i = 0; i < 3; i++) {
    if ((pa[i] ?? 0) !== (pb[i] ?? 0)) return (pa[i] ?? 0) < (pb[i] ?? 0);
  }
  return false;
}

import { SELF } from "cloudflare:test";
import { describe, expect, it } from "vitest";

const BASE = "https://hub.test";

async function login(id: number, user: string, machine: string, deviceId = "") {
  const r = await SELF.fetch(`${BASE}/v1/auth/exchange`, {
    method: "POST",
    body: JSON.stringify({ github_token: `gh-${id}-${user}`, machine, device_id: deviceId }),
  });
  return { status: r.status, body: (await r.json()) as any };
}

class Client {
  ws!: WebSocket;
  frames: any[] = [];
  waiters: Array<() => void> = [];
  static async connect(token: string, hello = true) {
    const c = new Client();
    const r = await SELF.fetch(`${BASE}/v1/connect`, { headers: { upgrade: "websocket", authorization: `Bearer ${token}` } });
    if (r.status !== 101) throw new Error(`connect ${r.status}`);
    c.ws = r.webSocket!;
    c.ws.accept();
    c.ws.addEventListener("message", (e) => {
      c.frames.push(JSON.parse(e.data as string));
      c.waiters.splice(0).forEach((w) => w());
    });
    if (hello) {
      c.send({ t: "hello", protocol_v: 1, client_version: "0.1.0" });
      await c.next((f) => f.t === "welcome");
    }
    return c;
  }
  send(f: unknown) {
    this.ws.send(JSON.stringify(f));
  }
  async next(pred: (f: any) => boolean, ms = 2000): Promise<any> {
    const deadline = Date.now() + ms;
    for (;;) {
      const i = this.frames.findIndex(pred);
      if (i >= 0) return this.frames.splice(i, 1)[0];
      if (Date.now() > deadline) throw new Error(`timeout; frames: ${JSON.stringify(this.frames)}`);
      await new Promise<void>((res) => {
        this.waiters.push(res);
        setTimeout(res, 50);
      });
    }
  }
  close() {
    this.ws.close(1000, "bye");
  }
}

let n = 0;
function envelope(to: Record<string, unknown>, extra: Record<string, unknown> = {}) {
  n++;
  return {
    v: 1,
    id: `msg_01TEST${String(n).padStart(20, "0")}`,
    kind: "prompt",
    from: { machine: "spoofed", session: "web", session_id: "s-web" },
    to,
    thread: "t",
    hops: 0,
    want_reply: true,
    ttl_s: 3600,
    created_at: new Date().toISOString(),
    body: "hello",
    ...extra,
  };
}

describe("auth", () => {
  it("issues device tokens and enforces unique machine names", async () => {
    const a = await login(101, "alice", "air");
    expect(a.status).toBe(200);
    expect(a.body.token).toMatch(/^ic1\.101\./);
    const clash = await login(101, "alice", "air");
    expect(clash.status).toBe(409);
    // Re-login with the same device id replaces the token instead.
    const again = await login(101, "alice", "air", a.body.device_id);
    expect(again.status).toBe(200);
    expect((await SELF.fetch(`${BASE}/v1/devices`, { headers: { authorization: `Bearer ${a.body.token}` } })).status).toBe(401);
  });

  it("rejects bad GitHub tokens and bad device tokens", async () => {
    const r = await SELF.fetch(`${BASE}/v1/auth/exchange`, { method: "POST", body: JSON.stringify({ github_token: "nope", machine: "x" }) });
    expect(r.status).toBe(401);
    const d = await SELF.fetch(`${BASE}/v1/devices`, { headers: { authorization: "Bearer ic1.5.01ARZ3NDEKTSV4RRFFQ69G5FAV.xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" } });
    expect(d.status).toBe(401);
  });
});

describe("routing", () => {
  it("routes, acks, stores offline, dedups, relays status", async () => {
    const air = (await login(202, "bob", "air")).body;
    const legion = (await login(202, "bob", "legion")).body;
    const ca = await Client.connect(air.token);
    let cl = await Client.connect(legion.token);
    cl.send({ t: "sessions_sync", full: true, upsert: [{ machine: "legion", name: "jarvis", session_id: "s-jarvis", agent: "codex", state: "idle" }] });
    await new Promise((r) => setTimeout(r, 50));

    // list sessions across devices
    ca.send({ t: "sessions_query" });
    const view = await ca.next((f) => f.t === "sessions_view");
    expect(view.sessions.map((s: any) => `${s.machine}/${s.name}`)).toContain("legion/jarvis");

    const e = envelope({ login: "bob", machine: "legion", session: "jarvis" });
    ca.send({ t: "envelope", envelope: e });
    expect((await ca.next((f) => f.t === "ack")).id).toBe(e.id);
    const got = await cl.next((f) => f.t === "envelope");
    expect(got.envelope.from.machine).toBe("air"); // hub overwrites from
    expect(got.envelope.from.user_id).toBe(202);
    expect(got.envelope.to.session_id).toBe("s-jarvis");
    cl.send({ t: "ack", id: e.id });
    expect((await ca.next((f) => f.t === "status")).status).toBe("at_device");
    cl.send({ t: "status", id: e.id, status: "delivered" });
    expect((await ca.next((f) => f.t === "status")).status).toBe("delivered");

    // duplicate: re-acked, not re-delivered
    ca.send({ t: "envelope", envelope: e });
    expect((await ca.next((f) => f.t === "ack")).id).toBe(e.id);
    await new Promise((r) => setTimeout(r, 100));
    expect(cl.frames.filter((f) => f.t === "envelope")).toHaveLength(0);

    // offline device: stored and replayed after reconnect
    cl.close();
    await new Promise((r) => setTimeout(r, 50));
    const e2 = envelope({ login: "bob", machine: "legion", session: "jarvis" });
    ca.send({ t: "envelope", envelope: e2 });
    await ca.next((f) => f.t === "ack");
    cl = await Client.connect(legion.token);
    expect((await cl.next((f) => f.t === "envelope")).envelope.id).toBe(e2.id);

    // replies skip session resolution
    const reply = envelope({ login: "bob", machine: "air", session: "cli", session_id: "cli" }, { kind: "reply", in_reply_to: e.id });
    cl.send({ t: "envelope", envelope: reply });
    await cl.next((f) => f.t === "ack");
    expect((await ca.next((f) => f.t === "envelope")).envelope.kind).toBe("reply");

    // unknown session fails
    const bad = envelope({ login: "bob", machine: "legion", session: "nope" });
    ca.send({ t: "envelope", envelope: bad });
    const st = await ca.next((f) => f.t === "status" && f.id === bad.id);
    expect(st.failure.reason).toBe("no_such_session");
    ca.close();
    cl.close();
  });

  it("stores status frames for an offline sender", async () => {
    const air = (await login(303, "carol", "air")).body;
    const legion = (await login(303, "carol", "legion")).body;
    let ca = await Client.connect(air.token);
    const cl = await Client.connect(legion.token);
    cl.send({ t: "sessions_sync", full: true, upsert: [{ machine: "legion", name: "w", session_id: "s-w" }] });
    await new Promise((r) => setTimeout(r, 50));
    const e = envelope({ login: "carol", machine: "legion", session: "w" });
    ca.send({ t: "envelope", envelope: e });
    await ca.next((f) => f.t === "ack");
    await cl.next((f) => f.t === "envelope");
    ca.close();
    await new Promise((r) => setTimeout(r, 50));
    cl.send({ t: "ack", id: e.id });
    cl.send({ t: "status", id: e.id, status: "delivered" });
    await new Promise((r) => setTimeout(r, 50));
    ca = await Client.connect(air.token);
    expect((await ca.next((f) => f.t === "status" && f.status === "at_device")).id).toBe(e.id);
    expect((await ca.next((f) => f.t === "status" && f.status === "delivered")).id).toBe(e.id);
    ca.close();
    cl.close();
  });

  it("rejects cross-user sends", async () => {
    const dave = (await login(404, "dave", "air")).body;
    await login(505, "erin", "box");
    const c = await Client.connect(dave.token);
    const e = envelope({ login: "erin", machine: "box", session: "x" });
    c.send({ t: "envelope", envelope: e });
    const st = await c.next((f) => f.t === "status" && f.id === e.id);
    expect(st.failure.reason).toBe("rejected_cross_user");
    c.close();
  });
});

describe("revocation", () => {
  it("disconnects a revoked device and refuses its token", async () => {
    const air = (await login(606, "frank", "air")).body;
    const legion = (await login(606, "frank", "legion")).body;
    const cl = await Client.connect(legion.token);
    const r = await SELF.fetch(`${BASE}/v1/devices/legion`, { method: "DELETE", headers: { authorization: `Bearer ${air.token}` } });
    expect(r.status).toBe(200);
    await cl.next((f) => f.t === "revoked");
    const again = await SELF.fetch(`${BASE}/v1/connect`, { headers: { upgrade: "websocket", authorization: `Bearer ${legion.token}` } });
    expect(again.status).toBe(401);
    const list = (await (await SELF.fetch(`${BASE}/v1/devices`, { headers: { authorization: `Bearer ${air.token}` } })).json()) as any;
    expect(list.devices.map((d: any) => d.machine)).toEqual(["air"]);
  });
});

describe("protocol", () => {
  it("rejects outdated clients and requires hello", async () => {
    const t = (await login(707, "gina", "air")).body.token;
    const c = await Client.connect(t, false);
    c.send({ t: "sessions_query" });
    expect((await c.next((f) => f.t === "error")).code).toBe("hello_required");
    c.send({ t: "hello", protocol_v: 2, client_version: "0.1.0" });
    expect((await c.next((f) => f.t === "error")).code).toBe("bad_protocol");
  });
});

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { managePaths } from "./path";
import { encodeFrame, FrameReader, prepareTailcatReload, TailcatTransport } from "./tailcat";
import { loadTailcat, prepareCachedTailcat } from "./tailcatWasm";

vi.mock("./tailcatWasm", () => ({ loadTailcat: vi.fn(), prepareCachedTailcat: vi.fn() }));
vi.mock("./path", () => ({ managePaths: vi.fn() }));
const environmentId = "primary";
const handshake = { version: 1, environmentId };
const config = { ...handshake, addr: "dial-address", token: "short-lived", stun: "" };
const json = (value: unknown) => encodeFrame(JSON.stringify(value));
const ready = json({ ...handshake, type: "ready" });
const request = {
  method: "GET",
  path: "/api/assets/a/b",
  headers: {},
  signal: new AbortController().signal,
} as const;

class Socket {
  private chunks: Uint8Array[] = [];
  private waiting: ((chunk: Uint8Array | null) => void) | undefined;
  write = vi.fn(async (_frame: Uint8Array) => {});
  close = vi.fn(() => this.waiting?.(null));
  read = () =>
    new Promise<Uint8Array | null>((resolve) => {
      const chunk = this.chunks.shift();
      if (chunk) resolve(chunk);
      else this.waiting = resolve;
    });
  push(chunk: Uint8Array) {
    if (!this.waiting) return this.chunks.push(chunk);
    this.waiting(chunk);
    this.waiting = undefined;
  }
  sent(index: number) {
    return JSON.parse(new TextDecoder().decode(this.write.mock.calls[index]![0].subarray(5)));
  }
}

describe("Tailcat stream framing", () => {
  it("accepts arbitrary fragmentation and coalescing without changing the input", async () => {
    const socket = new Socket();
    const binary = Uint8Array.of(1, 2, 3, 4);
    const bytes = new Uint8Array([...json({ value: "测试" }), ...encodeFrame(binary.buffer), 7, 8]);
    const copy = bytes.slice();
    for (const b of bytes.subarray(0, 8)) socket.push(Uint8Array.of(b));
    socket.push(bytes.subarray(8));
    const reader = new FrameReader(socket);
    expect(await reader.frame()).toEqual({ value: "测试" });
    expect(await reader.frame()).toEqual(binary.buffer);
    expect(await reader.read()).toEqual(Uint8Array.of(7, 8));
    expect(bytes).toEqual(copy);
    expect(encodeFrame(new ArrayBuffer(65535))).toHaveLength(65540);
    expect(() => encodeFrame(new ArrayBuffer(65536))).toThrow();
  });
  it.each([
    [0, 0, 0, 0, 1],
    [0, 1, 0, 1, 2],
    [0, 0, 0, 1, 3],
    [0, 0, 0, 2, 1, 255],
  ])("rejects invalid frames %j", async (...bytes: number[]) => {
    const socket = new Socket();
    socket.push(Uint8Array.from(bytes));
    await expect(new FrameReader(socket).frame()).rejects.toThrow();
  });
  it("decodes gzip RPC type-3 frames only when negotiated", async () => {
    const text = "hello-compressed-rpc-".repeat(100);
    const cs = new CompressionStream("gzip");
    const writer = cs.writable.getWriter();
    void writer.write(new TextEncoder().encode(text)).then(() => writer.close());
    const gz = new Uint8Array(await new Response(cs.readable).arrayBuffer());
    const frame = new Uint8Array(5 + gz.byteLength);
    new DataView(frame.buffer).setUint32(0, 1 + gz.byteLength);
    frame[4] = 3;
    frame.set(gz, 5);

    const allowed = new Socket();
    allowed.push(frame);
    expect(await new FrameReader(allowed).rpcText(true)).toBe(text);

    const disallowed = new Socket();
    disallowed.push(frame);
    await expect(new FrameReader(disallowed).rpcText(false)).rejects.toThrow();
  });
});

describe("Tailcat transport", () => {
  const setup = () => {
    const control = new Socket();
    const business = Object.assign(new Socket(), {
      dialPort: vi.fn(async (_port: number) => control),
      openPacketPath: () => null,
    });
    const dial = vi.fn(async () => business);
    vi.mocked(loadTailcat).mockResolvedValue(dial);
    const bootstrap = vi.fn(async () => Response.json(config));
    vi.stubGlobal("fetch", bootstrap);
    const transport = new TailcatTransport({
      environmentId,
      connectTimeoutMs: 20000,
      retryMinMs: 1000,
      retryMaxMs: 2000,
      onState: vi.fn(),
    });
    return { business, control, dial, bootstrap, transport };
  };
  let fixture: ReturnType<typeof setup>;
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal("window", Object.assign(new EventTarget(), { isSecureContext: true }));
    vi.stubGlobal("location", new URL("https://example.invalid/"));
    vi.stubGlobal("navigator", { onLine: true });
    vi.stubGlobal("RTCPeerConnection", vi.fn());
    vi.mocked(managePaths).mockImplementation(async (_stream, control, { signal, onDirect }) => {
      onDirect(false);
      await new Promise<void>((resolve) =>
        signal.addEventListener("abort", () => resolve(), { once: true }),
      );
      control.close();
    });
    fixture = setup();
  });
  afterEach(async () => {
    fixture.transport.close();
    await vi.advanceTimersByTimeAsync(0);
    vi.unstubAllGlobals();
    vi.unstubAllEnvs();
    vi.useRealTimers();
    vi.clearAllMocks();
  });
  async function promote(options: Parameters<typeof managePaths>[2]) {
    options.onDirect(true);
    options.onStats?.({ direct: true, probes: 3, acknowledged: 2 });
    options.onStats?.({ direct: true, probes: 5, acknowledged: 4 });
    await vi.advanceTimersByTimeAsync(1100);
  }
  async function connect() {
    const { business, control, transport } = fixture;
    business.push(ready);
    control.push(new Uint8Array([...ready, 9, 10]));
    transport.start();
    await vi.advanceTimersByTimeAsync(0);
    const [, raw, options] = vi.mocked(managePaths).mock.calls[0]!;
    return { raw, options };
  }
  function reloadFixture() {
    const values = new Map<string, string>();
    vi.stubGlobal("sessionStorage", {
      setItem: (key: string, value: string) => values.set(key, value),
      removeItem: (key: string) => values.delete(key),
      getItem: (key: string) => values.get(key),
    });
    vi.stubGlobal("performance", { now: Date.now, getEntriesByType: () => [{ type: "reload" }] });
    return values;
  }
  it("consumes only a confirmed direct timestamp on reload without another bootstrap", async () => {
    const values = reloadFixture();
    const { options } = await connect();
    options.onDirect(true);
    prepareTailcatReload();
    expect(prepareCachedTailcat).not.toHaveBeenCalled();
    await promote(options);
    expect([...values.values()]).toEqual([expect.stringMatching(/^\d+$/)]);
    vi.setSystemTime(Date.now() + 120000);
    window.dispatchEvent(new Event("pagehide"));
    prepareTailcatReload();
    prepareTailcatReload();
    expect(values.size).toBe(0);
    expect(prepareCachedTailcat).toHaveBeenCalledOnce();
    expect(fixture.bootstrap).toHaveBeenCalledOnce();
  });
  it.each(["expired", "unsupported", "offline", "lost", "navigate"])(
    "skips reload preparation when %s",
    async (kind) => {
      const values = reloadFixture();
      const { options } = await connect();
      await promote(options);
      expect(values.size).toBe(1);
      if (kind === "expired") vi.setSystemTime(Date.now() + 60000);
      if (kind === "unsupported") vi.stubGlobal("RTCPeerConnection", undefined);
      if (kind === "offline") vi.stubGlobal("navigator", { onLine: false });
      if (kind === "navigate")
        vi.stubGlobal("performance", {
          now: Date.now,
          getEntriesByType: () => [{ type: "navigate" }],
        });
      if (kind === "lost") {
        options.onDirect(false);
        expect(values.size).toBe(0);
      }
      prepareTailcatReload();
      expect(prepareCachedTailcat).not.toHaveBeenCalled();
      expect(values.size).toBe(0);
    },
  );
  it("keeps normal direct startup and offline teardown when storage throws", async () => {
    const denied = () => {
      throw new Error("disabled");
    };
    vi.stubGlobal("sessionStorage", { getItem: denied, setItem: denied, removeItem: denied });
    prepareTailcatReload();
    await promote((await connect()).options);
    expect(fixture.transport.isReady()).toBe(true);
    window.dispatchEvent(new Event("offline"));
    expect(fixture.transport.isReady()).toBe(false);
    expect(prepareCachedTailcat).not.toHaveBeenCalled();
  });
  it("bounds confirmation grace to a measured slow non-relay pair", async () => {
    const { transport } = fixture;
    const { options } = await connect();
    const pair = { generation: 1, local: "srflx", remote: "host" };
    for (const [rttMs, expected] of [
      [30, 0],
      [300, 2500],
      [1500, 4000],
    ] as const) {
      options.onStats?.({ ...pair, rttMs });
      expect(transport.confirmationGraceMs()).toBe(expected);
    }
    options.onStats?.({ ...pair, remote: "relay", rttMs: 300 });
    expect(transport.confirmationGraceMs()).toBe(0);
    options.onStats?.({ ...pair, rttMs: 300, retired: true });
    expect(transport.confirmationGraceMs()).toBe(0);
  });

  it("pauses admission without replacing the RPC generation or leaking bootstrap fields", async () => {
    const { transport, bootstrap } = fixture;
    bootstrap.mockResolvedValue(Response.json({ ...config, rpcVersion: 1, bulkProbeVersion: 1 }));
    vi.stubEnv("VITE_T3LITE_TRANSPORT_DEBUG", "1");
    const log = vi.spyOn(console, "info").mockImplementation(() => {});
    try {
      const { options } = await connect();
      expect(options.bulkProbes).toBe(true);
      await promote(options);
      const open = transport.rpcStream();
      expect(open).toBeTypeOf("function");
      options.onStats?.({ bufferedBytes: 300000, token: "secret-canary", local: "secret-canary" });
      options.onPause?.(true);
      expect(transport.isReady()).toBe(false);
      expect(transport.rpcStream()).toBeUndefined();
      const ready = transport.waitReady(2000, new AbortController().signal);
      options.onPause?.(false);
      expect(await ready).toBe(true);
      expect(transport.rpcStream()).toBe(open);
      options.onPause?.(true);
      options.onDirect(false);
      options.onPause?.(false);
      expect(transport.isReady()).toBe(false);
      const logs = JSON.stringify(log.mock.calls);
      expect(logs).toContain("resumed");
      expect(logs).not.toContain("secret-canary");
    } finally {
      log.mockRestore();
      vi.unstubAllEnvs();
    }
  });

  it("leaves attachments direct but retires an unavailable RPC port until a new generation", async () => {
    const { transport, bootstrap, business } = fixture;
    bootstrap.mockResolvedValue(Response.json({ ...config, rpcVersion: 1 }));
    const { options } = await connect();
    await promote(options);
    business.dialPort.mockRejectedValueOnce(new Error("RPC unavailable"));
    await expect(transport.rpcStream()!(new AbortController().signal)).rejects.toThrow(
      "RPC unavailable",
    );
    expect(transport.isReady()).toBe(true);
    expect(transport.rpcStream()).toBeUndefined();
    options.onDirect(false);
    await promote(options);
    expect(transport.rpcStream()).toBeTypeOf("function");
  });

  it("pins RPC dialing to the authenticated direct generation and preserves framing", async () => {
    const { transport, bootstrap, business } = fixture;
    bootstrap.mockResolvedValue(Response.json({ ...config, rpcVersion: 1 }));
    const { options } = await connect();
    expect(transport.rpcStream()).toBeUndefined();
    await promote(options);
    const rpc = new Socket();
    business.dialPort.mockResolvedValueOnce(rpc);
    const open = transport.rpcStream()!;
    const text = JSON.stringify({ data: "测".repeat(24000) });
    const frame = encodeFrame(text, 1 << 20);
    rpc.push(new Uint8Array([...ready, ...frame.subarray(0, 7)]));
    rpc.push(frame.subarray(7));
    const signal = new AbortController().signal;
    const socket = await open(signal);
    expect(business.dialPort).toHaveBeenLastCalledWith(8890);
    expect(rpc.sent(0)).toEqual({
      ...handshake,
      type: "auth",
      role: "rpc",
      token: config.token,
      orchestrationProtocol: 2,
    });
    expect(await socket.read()).toBe(text);
    await socket.write(text);
    expect(rpc.write).toHaveBeenCalledTimes(3);
    expect(rpc.write.mock.calls[1]![0].length).toBe(65536);
    options.onDirect(false);
    expect(rpc.close).toHaveBeenCalledOnce();
    await expect(open(signal)).rejects.toMatchObject({ name: "AbortError" });
    expect(transport.rpcStream()).toBeUndefined();
  });

  it("authenticates in order, forwards control leftovers and admits signed requests only when direct", async () => {
    const { business, bootstrap, dial, control, transport } = fixture;
    const { raw, options } = await connect();
    expect(bootstrap).toHaveBeenCalledWith(
      "/api/rtc/tailcat",
      expect.objectContaining({
        method: "POST",
        credentials: "same-origin",
        mode: "same-origin",
        redirect: "error",
        cache: "no-store",
        body: JSON.stringify(handshake),
      }),
    );
    expect(dial).toHaveBeenCalledWith({ addr: config.addr, port: 8888 });
    expect(business.dialPort).toHaveBeenCalledWith(8889);
    expect(business.sent(0)).toEqual({
      ...handshake,
      type: "auth",
      role: "business",
      token: config.token,
    });
    expect(control.sent(0)).toEqual({
      ...handshake,
      type: "auth",
      role: "control",
      token: config.token,
    });
    expect(await raw.read()).toEqual(Uint8Array.of(9, 10));
    await expect(transport.request(request)).rejects.toThrow();
    const waiting = transport.waitReady(2000, request.signal);
    await promote(options);
    expect(await waiting).toBe(true);
    options.onStats?.({ ...config, tx: 12, rx: "invalid" });
    const response = transport.request(request);
    const data = Uint8Array.of(0, 0, 0, 1, 65, 66);
    business.push(
      new Uint8Array([
        ...json({ type: "response", status: 200, id: 1, headers: {} }),
        ...encodeFrame(data.buffer),
        ...json({ type: "end", id: 1 }),
      ]),
    );
    await vi.advanceTimersByTimeAsync(1);
    expect(await (await response).text()).toBe("AB");
    expect(transport.stats()).toMatchObject({ bytesReceived: 2, tx: 12 });
    expect(JSON.stringify(transport.stats())).not.toMatch(/short-lived|dial-address|invalid/);
  });
  it("keeps ids monotonic across upgrades and drops old responses", async () => {
    const { transport, business } = fixture;
    const { options } = await connect();
    await promote(options);
    const first = transport.request(request);
    business.push(
      new Uint8Array([
        ...json({ type: "response", status: 204, id: 1, headers: {} }),
        ...json({ type: "end", id: 1 }),
      ]),
    );
    await vi.advanceTimersByTimeAsync(1);
    await first;
    await vi.advanceTimersByTimeAsync(0);
    options.onDirect(false);
    await promote(options);
    const second = transport.request(request);
    expect(business.sent(2).id).toBe(2);
    business.push(
      new Uint8Array([
        ...json({ type: "error", id: 1 }),
        ...json({ type: "response", id: 2, status: 204, headers: {} }),
      ]),
    );
    await vi.advanceTimersByTimeAsync(1);
    expect((await second).status).toBe(204);
  });
  it("discards queued writes and aborts all pending requests at downgrade", async () => {
    const { business, control, transport } = fixture;
    const { options } = await connect();
    await promote(options);
    const blocked = Promise.withResolvers<void>();
    business.write.mockReturnValueOnce(blocked.promise);
    const all = Promise.allSettled(Array.from({ length: 6 }, () => transport.request(request)));
    options.onDirect(false);
    options.onDirect(true);
    blocked.resolve();
    expect((await all).every((result) => result.status === "rejected")).toBe(true);
    await vi.advanceTimersByTimeAsync(0);
    expect(transport.isReady()).toBe(false);
    expect(business.write).toHaveBeenCalledTimes(2);
    expect(business.close).toHaveBeenCalled();
    expect(control.close).toHaveBeenCalled();
  });
  it("does not open control for a mismatched business ready", async () => {
    const { business, transport } = fixture;
    business.push(json({ ...handshake, type: "ready", environmentId: "other" }));
    transport.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(transport.stats()).toMatchObject({
      handshakeFailures: 1,
      iceFailures: 0,
      lastFailure: "business",
    });
    expect(business.dialPort).not.toHaveBeenCalled();
    expect(business.close).toHaveBeenCalled();
  });
  it("stays on HTTP for a missing or wrong environment configuration", async () => {
    const { bootstrap, transport, dial } = fixture;
    bootstrap.mockResolvedValue(Response.json({ ...config, environmentId: "other" }));
    transport.start();
    await vi.advanceTimersByTimeAsync(120000);
    expect(bootstrap).toHaveBeenCalledTimes(1);
    expect(dial).not.toHaveBeenCalled();
    expect(await transport.waitReady(2000, request.signal)).toBe(false);
  });
  it("uses only limited HTTP before dispatch and never replays an interrupted POST", async () => {
    vi.stubEnv("VITE_RTC_ASSETS", "tailcat");
    const session = await import("./session");
    const { business, control } = fixture;
    business.push(ready);
    control.push(ready);
    const stop = session.startAssetSession(environmentId);
    try {
      await vi.advanceTimersByTimeAsync(0);
      const input = {
        environmentId,
        url: "/api/attachments/upload/test?signature=example",
        file: new File(["data"], "test"),
        mimeType: "text/plain",
        signal: request.signal,
        onProgress: vi.fn(),
      };
      const { uploadFile } = await import("../connection/dataChannel");
      const relay = vi.fn();
      vi.stubGlobal(
        "XMLHttpRequest",
        class extends EventTarget {
          upload = new EventTarget();
          status = 204;
          headers = new Headers();
          open() {}
          setRequestHeader(name: string, value: string) {
            this.headers.set(name, value);
          }
          send() {
            relay(this.headers.has("X-T3lite-Relay"));
            this.dispatchEvent(new Event("load"));
            this.dispatchEvent(new Event("loadend"));
          }
        },
      );
      const dispatch = vi.fn();
      await uploadFile({ ...input, onDispatch: dispatch });
      expect(relay).toHaveBeenCalledWith(true);
      expect(business.write).toHaveBeenCalledTimes(1);
      const options = vi.mocked(managePaths).mock.calls[0]![2];
      await promote(options);
      await uploadFile({ ...input, environmentId: "other", onDispatch: dispatch });
      expect(relay).toHaveBeenLastCalledWith(false);
      const post = uploadFile({ ...input, onDispatch: dispatch });
      expect(business.sent(1)).toMatchObject({ method: "POST", path: input.url });
      options.onDirect(false);
      await expect(post).rejects.toThrow("Direct connection lost");
      expect(relay).toHaveBeenCalledTimes(2);
      expect(dispatch).toHaveBeenCalledTimes(3);
      expect(session.assetTransferStats()).toMatchObject({ state: "relay", relayUploadBytes: 4 });
    } finally {
      stop();
    }
    expect(window).not.toHaveProperty("__t3liteAssetStats");
  });
  it("closes a late dial after the session is stopped", async () => {
    const { business, transport, dial } = fixture;
    const opening = Promise.withResolvers<typeof business>();
    dial.mockReturnValueOnce(opening.promise);
    transport.start();
    await vi.advanceTimersByTimeAsync(0);
    transport.close();
    opening.resolve(business);
    await vi.advanceTimersByTimeAsync(0);
    expect(business.close).toHaveBeenCalled();
    expect(business.write).not.toHaveBeenCalled();
  });
  it.each([408, 429])("retries a transient bootstrap status %i after backoff", async (status) => {
    const { bootstrap, transport, dial } = fixture;
    bootstrap.mockResolvedValueOnce(new Response(null, { status }));
    transport.start();
    await vi.advanceTimersByTimeAsync(999);
    expect(bootstrap).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(bootstrap).toHaveBeenCalledTimes(2);
    expect(dial).toHaveBeenCalledTimes(1);
  });
  it("does not admit a request before peer confirmation or after an interrupted promotion", async () => {
    const { options } = await connect();
    const { transport, business } = fixture;
    options.onDirect(true);
    options.onStats?.({ direct: true, probes: 5, acknowledged: 4 });
    await vi.advanceTimersByTimeAsync(3000);
    expect(transport.isReady()).toBe(false);
    options.onStats?.({ direct: true, probes: 8, acknowledged: 5 });
    await vi.advanceTimersByTimeAsync(1000);
    expect(transport.isReady()).toBe(false);
    options.onDirect(false);
    options.onStats?.({ direct: true, probes: 9, acknowledged: 8 });
    await vi.advanceTimersByTimeAsync(5000);
    expect(transport.isReady()).toBe(false);
    expect(business.write).toHaveBeenCalledTimes(1);
  });
  it("whitelists generation stats and separates failures from retries", async () => {
    const { options } = await connect();
    const { transport } = fixture;
    options.onStats?.({
      generation: 1,
      local: "host",
      remote: "srflx",
      protocol: "udp",
      rttMs: 5,
      localSrflxSeen: false,
      gatherLimited: true,
      gatherMs: 2000,
      directMs: 2300,
    });
    expect(transport.stats()).toMatchObject({
      generation: 1,
      local: "host",
      remote: "srflx",
      protocol: "udp",
      rttMs: 5,
      localSrflxSeen: false,
      gatherLimited: true,
      gatherMs: 2000,
      directMs: 2300,
      iceFailures: 0,
    });
    options.onStats?.({ generation: 1, pathFailure: "probe", probeDisconnected: true });
    options.onStats?.({
      generation: 2,
      pathFailure: "ice",
      local: "private",
      protocol: "private",
      rttMs: Infinity,
      remoteHostSeen: "private",
    });
    options.onStats?.({ generation: 1, tx: 99 });
    expect(transport.stats()).toMatchObject({
      generation: 2,
      probeDisconnects: 1,
      iceFailures: 1,
      pathRetries: 1,
      lastPathFailure: "ice",
    });
    expect(transport.stats()).not.toHaveProperty("tx");
    expect(transport.stats()).not.toHaveProperty("rttMs");
    expect(JSON.stringify(transport.stats())).not.toMatch(/private|srflx/);
    transport.close();
    expect(transport.stats()).not.toHaveProperty("generation");
  });
  it("bounds retries after persistent failure", async () => {
    const { bootstrap, transport } = fixture;
    bootstrap.mockRejectedValue(new Error("hidden"));
    transport.start();
    await vi.advanceTimersByTimeAsync(120000);
    expect(bootstrap).toHaveBeenCalledTimes(5);
    expect(transport.stats()).toMatchObject({ lastFailure: "bootstrap", failures: 5, retries: 4 });
  });
});

import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { DirectTransport } from "./transport";

const environmentId = "test-environment";
const handshake = { version: 1, environmentId };
const answer = { ...handshake, token: "single-use", sdp: "test-answer" };
const request = {
  method: "GET",
  path: "/assets/a%20b?x=1",
  headers: { Range: "bytes=0-" },
  signal: new AbortController().signal,
} as const;
const response = {
  type: "response",
  id: 1,
  status: 206,
  headers: { "content-type": "text/plain" },
};

function packet(id: number, size: number) {
  const frame = new ArrayBuffer(size + 4);
  new DataView(frame).setUint32(0, id);
  return frame;
}

class Channel {
  onmessage?: (event: { data: string | ArrayBuffer }) => void;
  onopen?: () => void;
  onclose?: () => void;
  close = vi.fn();
  frames: ArrayBuffer[] = [];
  controls: Record<string, unknown>[] = [];
  send(data: string | ArrayBuffer) {
    if (typeof data === "string") this.controls.push(JSON.parse(data));
    else this.frames.push(data);
  }
  receive(frame: object) {
    this.onmessage?.({ data: frame instanceof ArrayBuffer ? frame : JSON.stringify(frame) });
  }
}

let peer: Peer;
let gathering: string;
class Peer extends EventTarget {
  channel = new Channel();
  iceGatheringState = gathering;
  localDescription = { sdp: "complete-offer" };
  createDataChannel = vi.fn(() => this.channel);
  createOffer = vi.fn(async () => ({ sdp: "initial-offer" }));
  setLocalDescription = vi.fn();
  setRemoteDescription = vi.fn(() => this.channel.onopen?.());
  close = vi.fn();
  stats = new Map<string, Record<string, unknown>>([
    ["transport", { type: "transport", selectedCandidatePairId: "p" }],
    [
      "p",
      {
        type: "candidate-pair",
        id: "p",
        state: "succeeded",
        localCandidateId: "l",
        remoteCandidateId: "r",
        currentRoundTripTime: 0.03,
      },
    ],
    [
      "l",
      {
        type: "local-candidate",
        candidateType: "host",
        protocol: "udp",
        address: "redacted-address",
      },
    ],
    ["r", { type: "remote-candidate", candidateType: "srflx" }],
  ]);
  getStats = vi.fn(async () => this.stats);
  constructor(readonly config: RTCConfiguration) {
    super();
    peer = this;
  }
}

let transport: DirectTransport;
const tick = () => vi.advanceTimersByTimeAsync(0);
async function ready() {
  transport.start();
  await tick();
  peer.channel.receive({ ...handshake, type: "ready" });
  await tick();
  expect(transport.isReady()).toBe(true);
  return peer.channel;
}

beforeEach(() => {
  vi.useFakeTimers();
  gathering = "complete";
  vi.stubGlobal("window", new EventTarget());
  vi.stubGlobal("location", new URL("https://test.invalid/"));
  vi.stubGlobal("RTCPeerConnection", Peer);
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => Response.json(answer)),
  );
  transport = new DirectTransport({
    environmentId,
    onState: vi.fn(),
    retryMinMs: 100,
    connectTimeoutMs: 500,
    iceServers: [{ urls: ["turn:invalid", "stun:test.invalid"], credential: "unused" }],
  });
});
afterEach(() => {
  transport.close();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("direct asset negotiation", () => {
  it("waits for complete ICE, business auth and a selected direct path", async () => {
    gathering = "gathering";
    transport.start();
    const waiting = transport.waitReady(500, request.signal);
    await tick();
    expect(fetch).not.toHaveBeenCalled();
    peer.iceGatheringState = "complete";
    peer.dispatchEvent(new Event("icegatheringstatechange"));
    await tick();
    expect(peer.config.iceServers).toEqual([{ urls: ["stun:test.invalid"] }]);
    expect(peer.createDataChannel).toHaveBeenCalledWith("t3lite-assets-v1", { ordered: true });
    expect(fetch).toHaveBeenCalledWith(
      new URL("https://test.invalid/api/rtc/offer"),
      expect.objectContaining({
        method: "POST",
        credentials: "same-origin",
        mode: "same-origin",
        redirect: "error",
        body: JSON.stringify({ ...handshake, sdp: "complete-offer" }),
      }),
    );
    expect(peer.channel.controls).toEqual([{ ...handshake, type: "auth", token: answer.token }]);
    expect(transport.isReady()).toBe(false);
    peer.stats.delete("transport");
    peer.channel.receive({ ...handshake, type: "ready" });
    await tick();
    expect(transport.isReady()).toBe(false);
    peer.stats.get("p")!.selected = true;
    await vi.advanceTimersByTimeAsync(150);
    expect(await waiting).toBe(true);
    expect(transport.stats()).toMatchObject({
      state: "direct",
      localCandidateType: "host",
      remoteCandidateType: "srflx",
      rttMs: 30,
    });
    expect(JSON.stringify(transport.stats())).not.toMatch(
      /single-use|redacted-address|test-answer/,
    );
    peer.stats.get("r")!.candidateType = "relay";
    await vi.advanceTimersByTimeAsync(2000);
    expect(transport.isReady()).toBe(false);
  });

  it.each(["l", "r"])("rejects a relay candidate on %s", async (id) => {
    transport.start();
    await tick();
    peer.stats.get(id)!.candidateType = "relay";
    peer.channel.receive({ ...handshake, type: "ready" });
    await tick();
    expect(transport.stats().state).toBe("relay");
    expect(peer.close).toHaveBeenCalled();
  });

  it("falls back on insecure origins or missing browser support", async () => {
    vi.stubGlobal("location", new URL("http://test.invalid"));
    transport.start();
    expect(await transport.waitReady(500, request.signal)).toBe(false);
    vi.stubGlobal("location", new URL("http://localhost"));
    vi.stubGlobal("RTCPeerConnection", undefined);
    transport.start();
    expect(transport.stats().state).toBe("relay");
    expect(fetch).not.toHaveBeenCalled();
  });

  it("honors abort and timeout and stops retries on close", async () => {
    transport.start();
    const abort = new AbortController();
    const waiting = transport.waitReady(900, abort.signal);
    abort.abort();
    expect(await waiting).toBe(false);
    const timeout = transport.waitReady(900, request.signal);
    await vi.advanceTimersByTimeAsync(500);
    expect(await timeout).toBe(false);
    transport.close();
    await vi.advanceTimersByTimeAsync(2000);
    expect(fetch).toHaveBeenCalledTimes(1);
  });
});

describe("direct asset streams", () => {
  it("aborts queued and active requests without sending queued frames", async () => {
    const ch = await ready();
    const signals = Array.from({ length: 5 }, () => new AbortController());
    const pending = Promise.allSettled(
      signals.map(({ signal }) => transport.request({ ...request, signal })),
    );
    for (const controller of signals.reverse()) controller.abort();
    expect((await pending).every((item) => item.status === "rejected")).toBe(true);
    expect(ch.controls.filter((frame) => frame.type === "cancel")).toHaveLength(4);
    expect(ch.controls.some((frame) => frame.id === 5)).toBe(false);
    expect(transport.stats()).toMatchObject({ active: 0, queued: 0 });
  });

  it("allows an early rejection without sending the body and ends an empty POST after continue", async () => {
    const ch = await ready();
    const denied = transport.request({ ...request, method: "POST", body: new Blob(["not sent"]) });
    ch.receive({ ...response, status: 413 });
    ch.receive({ type: "end", id: 1 });
    expect((await denied).status).toBe(413);
    expect(ch.frames).toHaveLength(0);
    const empty = transport.request({ ...request, method: "POST" });
    expect(ch.controls.at(-1)?.type).toBe("request");
    ch.receive({ type: "continue", id: 2 });
    expect(ch.controls.at(-1)).toEqual({ type: "end", id: 2 });
    ch.receive({ ...response, id: 2, status: 204 });
    ch.receive({ type: "end", id: 2 });
    expect((await empty).status).toBe(204);
  });

  it("closes a connection that exceeds the unconsumed download window", async () => {
    const ch = await ready();
    const pending = transport.request(request);
    ch.receive(response);
    const result = await pending;
    for (let i = 0; i < 16; i++) ch.receive(packet(1, 16384));
    expect(transport.isReady()).toBe(true);
    ch.receive(packet(1, 1));
    expect(transport.isReady()).toBe(false);
    await expect(result.arrayBuffer()).rejects.toThrow("Direct connection lost");
  });

  it("uses big-endian request IDs and grants download credit only as consumed", async () => {
    const ch = await ready();
    const pending = transport.request(request);
    expect(ch.controls.at(-1)).toEqual({
      type: "request",
      method: "GET",
      id: 1,
      headers: { range: "bytes=0-" },
      path: request.path,
      size: 0,
    });
    ch.receive(response);
    const result = await pending;
    ch.receive(packet(1, 3));
    ch.receive(packet(1, 4));
    await tick();
    expect(ch.controls).toHaveLength(2);
    const reader = result.body!.getReader();
    expect((await reader.read()).value).toHaveLength(3);
    expect(ch.controls.at(-1)).toEqual({ type: "ack", id: 1, bytes: 3 });
    ch.receive({ type: "end", id: 1 });
    expect((await reader.read()).value).toHaveLength(4);
    expect((await reader.read()).done).toBe(true);
    expect(transport.stats()).toMatchObject({ active: 0, bytesReceived: 7 });
  });

  it("gates POST on continue and respects incremental upload credit", async () => {
    const ch = await ready();
    const onProgress = vi.fn();
    const pending = transport.request({
      ...request,
      method: "POST",
      body: new Blob([new Uint8Array(262150)]),
      onProgress,
    });
    await tick();
    expect(ch.frames).toHaveLength(0);
    ch.receive({ type: "continue", id: 1 });
    await tick();
    expect(ch.frames).toHaveLength(16);
    expect(
      ch.frames.every((f) => f.byteLength === 16388 && new DataView(f).getUint32(0) === 1),
    ).toBe(true);
    ch.receive({ type: "ack", id: 1, bytes: 3 });
    await tick();
    expect(ch.frames.at(-1)?.byteLength).toBe(7);
    ch.receive({ type: "ack", id: 1, bytes: 3 });
    await tick();
    expect(ch.controls.at(-1)).toEqual({ type: "end", id: 1 });
    expect(onProgress).toHaveBeenLastCalledWith(1);
    ch.receive({ ...response, status: 204 });
    ch.receive({ type: "end", id: 1 });
    expect((await pending).body).toBeNull();
  });

  it("queues behind four active requests and never replays after disconnect", async () => {
    const ch = await ready();
    const pending = Promise.allSettled(Array.from({ length: 6 }, () => transport.request(request)));
    expect(transport.stats()).toMatchObject({ active: 4, queued: 2 });
    ch.receive(response);
    ch.receive({ type: "end", id: 1 });
    expect(ch.controls.at(-1)?.id).toBe(5);
    ch.onclose?.();
    expect((await pending).filter((r) => r.status === "rejected")).toHaveLength(5);
    await vi.advanceTimersByTimeAsync(100);
    const next = await ready();
    expect(next.controls).toHaveLength(1);
    expect(transport.stats()).toMatchObject({ active: 0, queued: 0 });
  });

  it("cancels a response consumer and times out a stalled request", async () => {
    const ch = await ready();
    const pending = transport.request(request);
    ch.receive(response);
    await (await pending).body!.cancel();
    expect(ch.controls.at(-1)).toEqual({ type: "cancel", id: 1 });
    const stalled = expect(transport.request(request)).rejects.toMatchObject({
      name: "TimeoutError",
    });
    await vi.advanceTimersByTimeAsync(60000);
    await stalled;
    expect(ch.controls.at(-1)).toEqual({ type: "cancel", id: 2 });
  });
});

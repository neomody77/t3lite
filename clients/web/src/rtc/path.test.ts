import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { managePaths } from "./path";

function offer(id: number, sdp = "v=0") {
  const bytes = new TextEncoder().encode(sdp);
  return Uint8Array.of(0, 0, 0, 5 + bytes.length, 1, 0, 0, 0, id, ...bytes);
}

class Peer {
  static all: Peer[] = [];
  constructor(readonly config: RTCConfiguration) {
    Peer.all.push(this);
  }
  connectionState = "connected";
  iceConnectionState = "connected";
  oniceconnectionstatechange!: () => void;
  onconnectionstatechange!: () => void;
  iceGatheringState = "complete";
  localDescription = { sdp: "answer" };
  setRemoteDescription = vi.fn(async () => {});
  createAnswer = async () => this.localDescription;
  setLocalDescription = async () => {};
  close = vi.fn();
  local = "host";
  remote = "prflx";
  getStats = vi.fn(
    async () =>
      new Map<string, unknown>([
        ["transport", { type: "transport", selectedCandidatePairId: "selected" }],
        [
          "selected",
          {
            id: "selected",
            type: "candidate-pair",
            state: "succeeded",
            currentRoundTripTime: 0.023,
            localCandidateId: "local",
            remoteCandidateId: "remote",
          },
        ],
        ["local", { candidateType: this.local, protocol: "udp", address: "private-address" }],
        ["remote", { candidateType: this.remote, address: "private-address" }],
      ]),
  );
  dc = {
    label: "tailcat-wg-v1",
    ordered: false,
    maxRetransmits: 0,
    readyState: "open",
    bufferedAmount: 0,
    send: vi.fn(),
    close: vi.fn(),
    onmessage: (_event: { data: ArrayBuffer }) => {},
  };
  ondatachannel!: (event: { channel: Peer["dc"] }) => void;
  open() {
    this.ondatachannel({ channel: this.dc });
  }
  message(kind: number, n = 1) {
    this.dc.onmessage({ data: Uint8Array.of(kind, 0, 0, 0, n).buffer });
  }
}

function run(stun = "", options: { disconnectGraceMs?: number; bulkProbes?: boolean } = {}) {
  const abort = new AbortController();
  const events: (boolean | string)[] = [];
  const stats: Record<string, unknown>[] = [];
  const path = {
    close: () => events.push("detach"),
    receive: vi.fn(() => true),
    setRelayBudget: vi.fn(() => true),
  };
  let push!: (bytes: Uint8Array | null) => void;
  let send!: (bytes: Uint8Array) => boolean;
  const control = {
    read: () =>
      new Promise<Uint8Array | null>((resolve) => {
        push = resolve;
      }),
    write: vi.fn(async (_data: Uint8Array) => {}),
    close: vi.fn(),
  };
  const done = managePaths(
    {
      openPacketPath(fn) {
        send = fn;
        return path;
      },
    },
    control,
    {
      ...options,
      onPause: (paused) => events.push(paused ? "pause" : "resume"),
      signal: abort.signal,
      stun,
      onDirect: (direct) => events.push(direct),
      onStats: (data) => stats.push(data),
    },
  );
  return {
    done,
    path,
    events,
    stats,
    control,
    abort: () => abort.abort(),
    send: (b: Uint8Array) => send(b),
    async push(bytes: Uint8Array | null) {
      push(bytes);
      await vi.advanceTimersByTimeAsync(0);
    },
    async open() {
      await this.push(offer(1));
      const pc = Peer.all[0]!;
      pc.open();
      await vi.advanceTimersByTimeAsync(0);
      return pc;
    },
  };
}

beforeEach(() => {
  vi.useFakeTimers();
  Peer.all = [];
  vi.stubGlobal("RTCPeerConnection", Peer);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

it("reassembles TCP frames, answers once, and isolates late messages across generations", async () => {
  const r = run("stun:localhost:3478");
  const data = offer(1);
  await r.push(data.slice(0, 3));
  await r.push(data.slice(3, 10));
  await r.push(data.slice(10));
  const pc = Peer.all[0]!;
  expect(pc.config.iceServers).toEqual([{ urls: "stun:localhost:3478" }]);
  expect(r.control.write).toHaveBeenCalledWith(offer(1, "answer"));
  pc.open();
  const late = pc.dc.onmessage;
  await r.push(Uint8Array.of(...offer(1, ""), ...offer(2), ...offer(1)));
  expect(Peer.all).toHaveLength(2);
  expect(pc.close).toHaveBeenCalledOnce();
  late({ data: Uint8Array.of(4, ...new Uint8Array(31)).buffer });
  expect(r.path.receive).not.toHaveBeenCalled();
  r.abort();
  await r.done;
  expect(r.control.close).toHaveBeenCalledOnce();
});

it.each([0, 1, 2, 3, null])(
  "admits only negotiated unordered retry policies: %s",
  async (maxRetransmits) => {
    const r = run();
    await r.push(offer(1));
    const pc = Peer.all[0]!;
    Object.assign(pc.dc, { maxRetransmits });
    pc.open();
    await vi.advanceTimersByTimeAsync(0);
    if (maxRetransmits === 0 || maxRetransmits === 2) {
      expect(r.stats.at(-1)).toMatchObject({ maxRetransmits });
      expect(pc.dc.close).not.toHaveBeenCalled();
    } else {
      expect(pc.dc.close).toHaveBeenCalledOnce();
      expect(r.path.setRelayBudget).not.toHaveBeenCalled();
    }
    r.abort();
    await r.done;
  },
);

it("requires a round trip and peer readiness, pauses before detaching, and reports sanitized stats", async () => {
  const r = run();
  const pc = await r.open();
  expect(pc.config.iceServers).toEqual([]);
  expect(r.path.setRelayBudget).toHaveBeenCalledWith(524288, 32768);
  const packet = new Uint8Array(32);
  packet[0] = 4;
  expect(r.send(packet)).toBe(false);
  pc.message(2);
  await vi.advanceTimersByTimeAsync(1000);
  expect(r.events).toEqual([false]);
  pc.message(3);
  await vi.advanceTimersByTimeAsync(1000);
  expect(r.events).toEqual([false, true]);
  expect(r.send(packet)).toBe(true);
  expect(r.send(packet.subarray(1))).toBe(false);
  expect(r.stats.at(-1)).toMatchObject({
    generation: 1,
    direct: true,
    local: "host",
    remote: "prflx",
    protocol: "udp",
    rttMs: 23,
    directMs: 1000,
  });
  expect(JSON.stringify(r.stats)).not.toContain("private-address");
  pc.remote = "relay";
  await vi.advanceTimersByTimeAsync(1000);
  expect(r.events).toEqual([false, true, false, "detach"]);
  expect(r.control.write).toHaveBeenLastCalledWith(offer(1, ""));
  r.abort();
  await r.done;
});

it.each(["relay", "unknown", ""])("never promotes a %s candidate", async (type) => {
  const r = run();
  const pc = await r.open();
  pc.local = type;
  pc.message(2);
  pc.message(3);
  await vi.advanceTimersByTimeAsync(16000);
  expect(r.events).toEqual([false, "detach"]);
  r.abort();
  await r.done;
});

it("publishes a fresh confirmation pong before the next poll, ignoring earlier probes", async () => {
  const r = run();
  const pc = await r.open();
  pc.message(2);
  pc.message(3);
  await vi.advanceTimersByTimeAsync(0);
  expect(r.stats.at(-1)).toMatchObject({ direct: true, probes: 2, acknowledged: 1 });
  expect(pc.dc.send).toHaveBeenLastCalledWith(Uint8Array.of(3, 0, 0, 0, 3));
  const snapshots = r.stats.length;
  pc.message(2, 2);
  expect(r.stats).toHaveLength(snapshots);
  pc.message(2, 3);
  expect(r.stats.at(-1)).toMatchObject({ direct: true, probes: 3, acknowledged: 3 });
  pc.message(2, 3);
  expect(r.stats).toHaveLength(snapshots + 1);
  r.abort();
  await r.done;
});

it("times out one-way failure despite repeated pongs and a stalled stats call", async () => {
  const r = run();
  const pc = await r.open();
  pc.remote = "srflx";
  pc.message(2);
  pc.message(3);
  await vi.advanceTimersByTimeAsync(0);
  pc.getStats.mockImplementation(() => new Promise(() => {}));
  for (let n = 2; n <= 6; n++) {
    pc.message(2, n);
    await vi.advanceTimersByTimeAsync(1000);
  }
  expect(pc.getStats).toHaveBeenCalledTimes(3);
  expect(r.stats.at(-1)).toMatchObject({ pathFailure: "probe", probeDisconnected: true });
  expect(r.events).toEqual([false, true, false, "detach"]);
  r.abort();
  await r.done;
});

it.each([
  "turn:localhost:1",
  "stun:localhost",
  "stun:localhost:0",
  "stun:localhost:65536",
  "stun:user@localhost:1",
  "stun:localhost:1?transport=tcp",
])("rejects %s", async (url) => {
  const r = run(url);
  await expect(r.done).rejects.toThrow("STUN");
  expect(Peer.all).toHaveLength(0);
  expect(r.control.close).toHaveBeenCalledOnce();
});

it("bounds a stalled read or write even if close never resolves pending IO", async () => {
  const r = run();
  const rejected = expect(r.done).rejects.toThrow("control stream");
  await vi.advanceTimersByTimeAsync(75000);
  await rejected;
  expect(r.control.close).toHaveBeenCalledOnce();
  const w = run();
  w.control.write.mockImplementation(() => new Promise(() => {}));
  const writeRejected = expect(w.done).rejects.toThrow("control stream");
  await w.push(offer(1));
  await vi.advanceTimersByTimeAsync(5000);
  await writeRejected;
  expect(w.control.close).toHaveBeenCalledOnce();
});

it("rejects oversized frames before reading SDP", async () => {
  const r = run();
  const rejected = expect(r.done).rejects.toThrow("control stream");
  await r.push(Uint8Array.of(0, 2, 0, 6, 1, 0, 0, 0, 1));
  await rejected;
  expect(r.control.close).toHaveBeenCalledOnce();
});

const host = "a=candidate:1 1 udp 100 private.local 5000 typ host";
const srflx = "a=candidate:2 1 udp 50 192.0.2.1 5001 typ srflx";
class Gathering extends Peer {
  override iceGatheringState = "gathering";
  override localDescription = { sdp: host };
  onicecandidate?: () => void;
  onicegatheringstatechange?: () => void;
}
it("bounds STUN gathering with a usable host and summarizes only the SDP sent", async () => {
  vi.stubGlobal("RTCPeerConnection", Gathering);
  const r = run("stun:localhost:3478");
  await r.push(offer(1, srflx));
  await vi.advanceTimersByTimeAsync(1999);
  expect(r.control.write).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(1);
  expect(r.control.write).toHaveBeenCalledWith(offer(1, host));
  expect(r.stats.at(-1)).toMatchObject({
    generation: 1,
    localHostSeen: true,
    localSrflxSeen: false,
    remoteHostSeen: false,
    remoteSrflxSeen: true,
    gatherMs: 2000,
    gatherLimited: true,
  });
  expect(JSON.stringify(r.stats)).not.toMatch(/private|192\.0|localhost|candidate:/);
  await r.push(offer(2));
  r.abort();
  await r.done;
  expect(vi.getTimerCount()).toBe(0);
});
it("waits for a late usable candidate, sends once, and ignores retired gathering callbacks", async () => {
  vi.stubGlobal("RTCPeerConnection", Gathering);
  const r = run("stun:localhost:3478");
  await r.push(offer(1));
  const pc = Peer.all[0] as Gathering;
  pc.localDescription.sdp = "v=0";
  await vi.advanceTimersByTimeAsync(3000);
  expect(r.control.write).not.toHaveBeenCalled();
  pc.localDescription.sdp = srflx;
  pc.onicecandidate?.();
  await vi.advanceTimersByTimeAsync(0);
  expect(r.control.write).toHaveBeenCalledWith(offer(1, srflx));
  await r.push(offer(2));
  const old = Peer.all[1] as Gathering;
  const late = old.onicegatheringstatechange;
  await r.push(offer(3));
  old.iceGatheringState = "complete";
  late?.();
  const next = Peer.all[2] as Gathering;
  next.iceGatheringState = "complete";
  next.onicegatheringstatechange?.();
  await vi.advanceTimersByTimeAsync(0);
  expect(r.control.write).toHaveBeenCalledTimes(2);
  expect(r.stats.at(-1)).toMatchObject({
    generation: 3,
    gatherLimited: false,
    localSrflxSeen: false,
  });
  r.abort();
  await r.done;
});
it("separates failed SDP negotiation and ICE timeout", async () => {
  vi.stubGlobal(
    "RTCPeerConnection",
    class extends Peer {
      override setRemoteDescription = vi.fn(async () => {
        throw new Error("private");
      });
    },
  );
  const r = run();
  await r.push(offer(1));
  expect(r.stats.at(-1)).toMatchObject({ pathFailure: "negotiation" });
  vi.stubGlobal("RTCPeerConnection", Peer);
  await r.push(offer(2));
  await vi.advanceTimersByTimeAsync(11999);
  expect(r.stats.at(-1)?.pathFailure).toBeUndefined();
  await vi.advanceTimersByTimeAsync(1);
  expect(r.stats.at(-1)).toMatchObject({ generation: 2, pathFailure: "ice" });
  await r.push(offer(3));
  expect(r.stats.at(-1)).toMatchObject({ generation: 3 });
  r.abort();
  await r.done;
});

it("does not shorten gathering without STUN", async () => {
  vi.stubGlobal("RTCPeerConnection", Gathering);
  const r = run();
  await r.push(offer(1));
  await vi.advanceTimersByTimeAsync(3000);
  expect(r.control.write).not.toHaveBeenCalled();
  r.abort();
  await r.done;
  expect(vi.getTimerCount()).toBe(0);
});
it("keeps the overall deadline when no usable candidate arrives", async () => {
  vi.stubGlobal("RTCPeerConnection", Gathering);
  const r = run("stun:localhost:3478");
  await r.push(offer(1));
  Peer.all[0]!.localDescription.sdp = "a=candidate:1 1 udp 42 0.0.0.0 0 typ host";
  await vi.advanceTimersByTimeAsync(29999);
  expect(r.control.write).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(1);
  expect(r.control.write).toHaveBeenCalledWith(offer(1, ""));
  expect(r.stats.at(-1)).toMatchObject({
    pathFailure: "gather",
    gatherMs: 30000,
    localHostSeen: false,
    localSrflxSeen: false,
  });
  r.abort();
  await r.done;
});
it("discards a stats promise resolved after retirement", async () => {
  const r = run();
  const pc = await r.open();
  const report = await pc.getStats();
  let resolve!: (data: typeof report) => void;
  pc.getStats.mockImplementation(
    () =>
      new Promise((done) => {
        resolve = done;
      }),
  );
  await vi.advanceTimersByTimeAsync(1000);
  await r.push(offer(1, ""));
  resolve(report);
  await vi.advanceTimersByTimeAsync(0);
  expect(r.stats.at(-1)).toEqual({ generation: 1, retired: true });
  r.abort();
  await r.done;
});

async function promoted(options?: Parameters<typeof run>[1]) {
  const r = run("", options);
  const pc = await r.open();
  pc.message(2);
  pc.message(3);
  await vi.advanceTimersByTimeAsync(0);
  expect(r.events).toEqual([false, true]);
  return { r, pc };
}

it("retains only valid WG packets during a pause and requires a fresh round trip and peer readiness", async () => {
  const { r, pc } = await promoted();
  const packet = Uint8Array.of(4, ...new Uint8Array(31));
  pc.connectionState = "disconnected";
  pc.onconnectionstatechange();
  expect(r.stats.at(-1)).toMatchObject({ direct: true, paused: true });
  expect(r.send(packet)).toBe(true);
  expect(pc.dc.send).toHaveBeenLastCalledWith(packet);
  pc.dc.bufferedAmount = 1 << 20;
  expect(r.send(packet)).toBe(true);
  expect(r.send(packet.subarray(1))).toBe(false);
  pc.dc.bufferedAmount = 0;
  pc.dc.send.mockImplementationOnce(() => {
    throw new Error("busy");
  });
  expect(r.send(packet)).toBe(true);
  await vi.advanceTimersByTimeAsync(900);
  pc.connectionState = "connected";
  pc.onconnectionstatechange();
  pc.message(3, 2); // queued before the selected pair was rechecked
  await vi.advanceTimersByTimeAsync(0);
  expect(pc.dc.send).toHaveBeenLastCalledWith(Uint8Array.of(1, 0, 0, 0, 4));
  pc.message(2, 3);
  pc.message(3, 1);
  await vi.advanceTimersByTimeAsync(0);
  expect(r.stats.at(-1)).toMatchObject({ paused: true, acknowledged: 1, tx: 32 });
  pc.message(2, 4);
  await vi.advanceTimersByTimeAsync(0);
  expect(r.events).toEqual([false, true, "pause"]);
  pc.message(3, 3);
  await vi.advanceTimersByTimeAsync(800);
  expect(r.events).toEqual([false, true, "pause", "resume"]);
  expect(r.stats.at(-1)).toMatchObject({ paused: false, shortRecoveries: 1, direct: true });
  pc.dc.bufferedAmount = 1 << 20;
  expect(r.send(packet)).toBe(false);
  r.abort();
  await r.done;
  expect(vi.getTimerCount()).toBe(0);
});

it.each([
  [undefined, 1500],
  [400, 400],
  [9000, 3000],
  [0, 0],
])("bounds repeated ICE loss with grace %s", async (disconnectGraceMs, duration) => {
  const { r, pc } = await promoted(disconnectGraceMs === undefined ? {} : { disconnectGraceMs });
  pc.iceConnectionState = "disconnected";
  pc.oniceconnectionstatechange();
  if (duration) {
    await vi.advanceTimersByTimeAsync(duration - 1);
    pc.oniceconnectionstatechange();
    expect(r.events).toEqual([false, true, "pause"]);
    await vi.advanceTimersByTimeAsync(1);
  }
  expect(pc.close).toHaveBeenCalledOnce();
  expect(r.events).toEqual(
    duration ? [false, true, "pause", false, "resume", "detach"] : [false, true, false, "detach"],
  );
  expect(r.control.write).toHaveBeenLastCalledWith(offer(1, ""));
  r.abort();
  await r.done;
});

it("rechecks a missing selected pair without re-promoting", async () => {
  const { r, pc } = await promoted();
  pc.getStats.mockResolvedValueOnce(new Map());
  await vi.advanceTimersByTimeAsync(1200);
  expect(r.events).toEqual([false, true, "pause"]);
  pc.message(3, 2);
  pc.message(2, 5);
  await vi.advanceTimersByTimeAsync(0);
  expect(r.events).toEqual([false, true, "pause", "resume"]);
  r.abort();
  await r.done;
});

it("cannot resume from a stats request started before the loss", async () => {
  const { r, pc } = await promoted();
  const report = await pc.getStats();
  let resolve!: (data: typeof report) => void;
  pc.getStats
    .mockImplementationOnce(
      () =>
        new Promise((done) => {
          resolve = done;
        }),
    )
    .mockImplementation(() => new Promise(() => {}));
  await vi.advanceTimersByTimeAsync(1000);
  pc.iceConnectionState = "disconnected";
  pc.oniceconnectionstatechange();
  pc.iceConnectionState = "completed";
  pc.oniceconnectionstatechange();
  pc.message(2, 5);
  pc.message(3, 2);
  resolve(report);
  await vi.advanceTimersByTimeAsync(1500);
  expect(r.stats.at(-1)).toMatchObject({ direct: false, shortRecoveries: 0, pathFailure: "ice" });
  r.abort();
  await r.done;
});

it.each(["failed", "closed", "relay", "abort", "retire"])(
  "immediately retires paused path on %s",
  async (reason) => {
    const { r, pc } = await promoted();
    pc.connectionState = "disconnected";
    pc.onconnectionstatechange();
    if (reason === "relay") {
      pc.local = "relay";
      await vi.advanceTimersByTimeAsync(200);
    } else if (reason === "abort") {
      r.abort();
      expect(r.send(Uint8Array.of(4, ...new Uint8Array(31)))).toBe(false);
      await r.done;
    } else if (reason === "retire") await r.push(offer(1, ""));
    else {
      pc.iceConnectionState = reason;
      pc.oniceconnectionstatechange();
    }
    expect(pc.close).toHaveBeenCalledOnce();
    expect(r.events).toEqual([false, true, "pause", false, "resume", "detach"]);
    r.abort();
    await r.done;
    expect(vi.getTimerCount()).toBe(0);
  },
);

function bulk(kind: number, seq: number) {
  const data = new Uint8Array(1200);
  data[0] = kind;
  new DataView(data.buffer).setUint32(1, seq);
  return data;
}
it("keeps optional bulk probes separate from WireGuard and from health", async () => {
  const { r, pc } = await promoted({ bulkProbes: true });
  expect(pc.dc.send).toHaveBeenCalledWith(bulk(0x71, 1));
  await vi.advanceTimersByTimeAsync(23);
  for (const seq of [2, 1, 1]) pc.dc.onmessage({ data: bulk(0x72, seq).buffer });
  const malformed = bulk(0x71, 1);
  malformed[1199] = 1;
  pc.dc.onmessage({ data: malformed.buffer });
  for (const seq of [0xabcdef12, 3]) pc.dc.onmessage({ data: bulk(0x71, seq).buffer });
  expect(pc.dc.send).toHaveBeenLastCalledWith(bulk(0x72, 0xabcdef12));
  expect(r.path.receive).not.toHaveBeenCalled();
  pc.dc.onmessage({ data: bulk(4, 0).buffer });
  expect(r.path.receive).toHaveBeenCalledOnce();
  pc.dc.bufferedAmount = 27;
  for (let n = 3; n <= 33; n++) {
    pc.message(2, n);
    pc.message(3, n);
    await vi.advanceTimersByTimeAsync(1000);
  }
  expect(pc.dc.send).toHaveBeenCalledWith(bulk(0x71, 2));
  expect(r.stats.at(-1)).toMatchObject({
    direct: true,
    bulkProbesSent: 2,
    bulkProbesAcked: 1,
    bulkRttMs: 23,
    bufferedBytes: 27,
  });
  r.abort();
  await r.done;
  expect(vi.getTimerCount()).toBe(0);
});
it("does not send or acknowledge bulk probes by default", async () => {
  const { r, pc } = await promoted();
  pc.dc.onmessage({ data: bulk(0x71, 1).buffer });
  expect(pc.dc.send.mock.calls.every(([data]) => data.length === 5)).toBe(true);
  r.abort();
  await r.done;
});

it("never absorbs outbound packets or delays failure before promotion", async () => {
  const r = run();
  const pc = await r.open();
  pc.connectionState = "disconnected";
  pc.onconnectionstatechange();
  expect(r.send(Uint8Array.of(4, ...new Uint8Array(31)))).toBe(false);
  expect(r.events).toEqual([false, "detach"]);
  expect(pc.close).toHaveBeenCalledOnce();
  r.abort();
  await r.done;
});

it("does not use a bulk round trip as a recovery signal", async () => {
  const { r, pc } = await promoted({ bulkProbes: true });
  pc.connectionState = "disconnected";
  pc.onconnectionstatechange();
  pc.connectionState = "connected";
  pc.onconnectionstatechange();
  await vi.advanceTimersByTimeAsync(20);
  pc.dc.onmessage({ data: bulk(0x72, 1).buffer });
  pc.message(3, 2);
  await vi.advanceTimersByTimeAsync(1480);
  expect(r.stats.at(-1)).toMatchObject({
    bulkProbesAcked: 1,
    shortRecoveries: 0,
    pathFailure: "ice",
  });
  r.abort();
  await r.done;
});

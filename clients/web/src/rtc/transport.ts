import { Transfers, type AssetRequest } from "./transfers";

type State = "connecting" | "direct" | "relay" | "reconnecting" | "offline";
interface Options {
  environmentId: string;
  onState: (state: State) => void;
  iceServers?: RTCIceServer[];
  connectTimeoutMs?: number;
  retryMinMs?: number;
  retryMaxMs?: number;
}

type Pair = RTCIceCandidatePairStats & { selected?: boolean };
function directPath(report: RTCStatsReport) {
  const pairs: Pair[] = [];
  const ids = new Set<string>();
  report.forEach((stat) => {
    if (stat.type === "transport" && stat.selectedCandidatePairId)
      ids.add(stat.selectedCandidatePairId);
    if (stat.type === "candidate-pair") pairs.push(stat);
  });
  // Firefox exposes selected on the pair. Older WebKit only reports nomination.
  const selected = pairs.filter((pair) => pair.selected);
  const candidates = ids.size
    ? pairs.filter((pair) => ids.has(pair.id))
    : pairs.some((pair) => typeof pair.selected === "boolean")
      ? selected
      : pairs.filter((pair) => pair.nominated && pair.state === "succeeded");
  const [pair] = candidates;
  if (ids.size > 1 || candidates.length !== 1 || !pair || pair.state !== "succeeded") return;
  const local = report.get(pair.localCandidateId);
  const remote = report.get(pair.remoteCandidateId);
  if (local?.candidateType === "relay" || remote?.candidateType === "relay")
    throw new Error("Relay path");
  const direct = ["host", "srflx", "prflx"];
  if (!direct.includes(local?.candidateType) || !direct.includes(remote?.candidateType)) return;
  return {
    localCandidateType: local.candidateType,
    remoteCandidateType: remote.candidateType,
    protocol: ["udp", "tcp"].includes(local.protocol) ? local.protocol : undefined,
    rttMs:
      typeof pair.currentRoundTripTime === "number" ? pair.currentRoundTripTime * 1000 : undefined,
    availableOutgoingBitrate: pair.availableOutgoingBitrate,
    pairBytesSent: pair.bytesSent,
    pairBytesReceived: pair.bytesReceived,
  };
}

function stunOnly(servers: RTCIceServer[]) {
  return servers.flatMap((server) => {
    const urls = [server.urls].flat().filter((url) => /^stuns?:[^\s]+$/i.test(url));
    return urls.length ? [{ urls }] : [];
  });
}

function gather(peer: RTCPeerConnection, signal: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    const check = () => {
      if (!signal.aborted && peer.iceGatheringState !== "complete") return;
      peer.removeEventListener("icegatheringstatechange", check);
      signal.removeEventListener("abort", check);
      if (signal.aborted) reject(signal.reason);
      else resolve();
    };
    peer.addEventListener("icegatheringstatechange", check);
    signal.addEventListener("abort", check);
    check();
  });
}

export class DirectTransport {
  private running = false;
  private state: State = "offline";
  private attempt?: AbortController;
  private retry?: ReturnType<typeof setTimeout>;
  private failures = 0;
  private attempts = 0;
  private successes = 0;
  private disconnects = 0;
  private lastConnectMs: number | undefined;
  private lastFailure: string | undefined;
  private stage = "ice";
  private sent = 0;
  private received = 0;
  private transfers: Transfers | undefined;
  private path: ReturnType<typeof directPath>;
  private readonly waiters = new Set<(ready: boolean) => void>();

  constructor(private readonly options: Options) {}

  start(): void {
    if (this.running) return;
    if (
      typeof window === "undefined" ||
      typeof RTCPeerConnection !== "function" ||
      typeof ReadableStream !== "function" ||
      typeof Response !== "function" ||
      typeof fetch !== "function" ||
      !(
        location.protocol === "https:" ||
        (location.protocol === "http:" &&
          ["localhost", "127.0.0.1", "[::1]"].includes(location.hostname))
      )
    ) {
      this.setState("relay");
      return;
    }
    this.running = true;
    window.addEventListener("offline", this.offline);
    window.addEventListener("online", this.connect);
    this.connect();
  }

  close(): void {
    if (this.running) {
      this.running = false;
      window.removeEventListener("offline", this.offline);
      window.removeEventListener("online", this.connect);
    }
    this.failures = 0;
    this.offline();
  }

  isReady(): boolean {
    return this.transfers !== undefined;
  }

  waitReady(timeoutMs: number, signal: AbortSignal): Promise<boolean> {
    if (signal.aborted || !this.running || this.state === "offline") return Promise.resolve(false);
    if (this.isReady() || timeoutMs <= 0) return Promise.resolve(this.isReady());
    return new Promise((resolve) => {
      const finish = (ready: boolean) => {
        clearTimeout(timer);
        signal.removeEventListener("abort", abort);
        this.waiters.delete(finish);
        resolve(ready);
      };
      const abort = () => finish(false);
      const timer = setTimeout(abort, timeoutMs);
      this.waiters.add(finish);
      signal.addEventListener("abort", abort, { once: true });
    });
  }

  request(input: AssetRequest): Promise<Response> {
    if (!this.transfers) return Promise.reject(new Error("Direct connection unavailable"));
    return this.transfers.request(input);
  }

  stats(): Readonly<Record<string, unknown>> {
    return {
      state: this.state,
      ...this.path,
      ...this.transfers?.stats(),
      attempts: this.attempts,
      successes: this.successes,
      disconnects: this.disconnects,
      lastConnectMs: this.lastConnectMs,
      lastFailure: this.lastFailure,
      bytesSent: this.sent + (this.transfers?.sent ?? 0),
      bytesReceived: this.received + (this.transfers?.received ?? 0),
    };
  }

  private setState(state: State) {
    if (state === "direct" || state === "offline" || state === "relay") {
      for (const finish of this.waiters) finish(state === "direct");
    }
    if (state === this.state) return;
    this.state = state;
    this.options.onState(state);
  }

  private reset() {
    clearTimeout(this.retry);
    this.attempt?.abort();
    delete this.attempt;
    if (this.transfers) {
      this.sent += this.transfers.sent;
      this.received += this.transfers.received;
      this.disconnects++;
      this.transfers.close();
    }
    this.transfers = undefined;
    this.path = undefined;
  }

  private offline = () => {
    this.reset();
    this.setState("offline");
  };

  private connect = () => {
    if (!this.running || this.attempt) return;
    if (navigator.onLine === false) return this.offline();
    clearTimeout(this.retry);
    const attempt = new AbortController();
    this.attempt = attempt;
    const { signal } = attempt;
    this.stage = "gather";
    this.attempts++;
    const started = performance.now();
    const fail = () => {
      if (signal.aborted) return;
      this.lastFailure = this.stage;
      this.reset();
      const min = this.options.retryMinMs ?? 2_000;
      const max = this.options.retryMaxMs ?? 60_000;
      const delay = Math.min(max, min * 2 ** Math.min(this.failures++, 16));
      this.retry = setTimeout(this.connect, delay);
      this.setState("relay");
    };
    const timeout = setTimeout(fail, this.options.connectTimeoutMs ?? 15_000);
    signal.addEventListener("abort", () => clearTimeout(timeout), { once: true });
    this.setState(this.failures ? "reconnecting" : "connecting");
    if (!signal.aborted)
      void this.negotiate(signal, fail, () => {
        clearTimeout(timeout);
        this.stage = "disconnected";
        this.successes++;
        this.lastConnectMs = Math.round(performance.now() - started);
      }).catch(fail);
  };

  private async negotiate(signal: AbortSignal, fail: () => void, connected: () => void) {
    const { environmentId, iceServers = [] } = this.options;
    const peer = new RTCPeerConnection({ iceServers: stunOnly(iceServers) });
    signal.addEventListener("abort", () => peer.close(), { once: true });
    peer.onconnectionstatechange = peer.oniceconnectionstatechange = () => {
      if (
        [peer.connectionState, peer.iceConnectionState].some((state) =>
          ["closed", "failed", "disconnected"].includes(state),
        )
      )
        fail();
    };
    const channel = peer.createDataChannel("t3lite-assets-v1", { ordered: true });
    channel.binaryType = "arraybuffer";
    channel.onclose = channel.onerror = fail;
    let authenticated = false;
    let ready = false;
    let poll: ReturnType<typeof setTimeout>;
    signal.addEventListener(
      "abort",
      () => {
        clearTimeout(poll);
        channel.close();
      },
      { once: true },
    );
    const verify = async () => {
      try {
        const report = await peer.getStats();
        if (signal.aborted) return;
        const path = directPath(report);
        if (path) {
          this.path = path;
          if (!this.transfers) {
            connected();
            this.failures = 0;
            this.transfers = new Transfers(channel, fail);
            this.setState("direct");
          }
        } else if (this.transfers) return fail();
        if (!signal.aborted) poll = setTimeout(verify, path ? 2_000 : 150);
      } catch {
        fail();
      }
    };
    channel.onmessage = (event) => {
      if (signal.aborted) return;
      try {
        const frame = typeof event.data === "string" ? JSON.parse(event.data) : event.data;
        if (!ready) {
          if (
            !authenticated ||
            frame.type !== "ready" ||
            frame.version !== 1 ||
            frame.environmentId !== environmentId
          )
            return fail();
          ready = true;
          this.stage = "path-verification";
          void verify();
        } else if (this.transfers) this.transfers.receive(frame);
        else fail();
      } catch {
        fail();
      }
    };
    await peer.setLocalDescription(await peer.createOffer());
    await gather(peer, signal);
    const sdp = peer.localDescription?.sdp;
    if (!sdp || signal.aborted) return fail();
    this.stage = "signaling";
    const response = await fetch(new URL("/api/rtc/offer", location.origin), {
      method: "POST",
      credentials: "same-origin",
      mode: "same-origin",
      redirect: "error",
      cache: "no-store",
      signal,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ version: 1, environmentId, sdp }),
    });
    if (!response.ok) return fail();
    const answer = await response.json();
    if (
      signal.aborted ||
      answer.version !== 1 ||
      answer.environmentId !== environmentId ||
      typeof answer.sdp !== "string" ||
      !answer.sdp ||
      /\btyp\s+relay\b/i.test(answer.sdp) ||
      typeof answer.token !== "string" ||
      !answer.token
    )
      return fail();
    this.stage = "ice";
    channel.onopen = () => {
      channel.onopen = null;
      if (signal.aborted) return;
      this.stage = "auth";
      try {
        authenticated = true;
        channel.send(
          JSON.stringify({ type: "auth", version: 1, token: answer.token, environmentId }),
        );
      } catch {
        fail();
      }
    };
    await peer.setRemoteDescription({ type: "answer", sdp: answer.sdp });
  }
}

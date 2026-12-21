type PacketPath = {
  close(): void;
  receive(data: Uint8Array): boolean;
  setRelayBudget(rate: number, burst: number): boolean;
};
type Stream = { openPacketPath(send: (data: Uint8Array) => boolean): PacketPath | null };
type Control = {
  read(): Promise<Uint8Array | null>;
  write(data: Uint8Array): Promise<void>;
  close(): void;
};
type Options = {
  /** Empty or a trusted self-hosted stun:host:port. */
  stun: string;
  signal: AbortSignal;
  /** Synchronously pause bulk transfers on false. */
  onDirect: (direct: boolean) => void;
  onPause?: (paused: boolean) => void;
  disconnectGraceMs?: number;
  bulkProbes?: boolean;
  onStats?: (stats: Record<string, unknown>) => void;
};

const maxSDP = 128 * 1024;
const stale = 5000;
const ping = 1,
  pong = 2,
  ready = 3,
  bulkProbe = 0x71,
  bulkAck = 0x72;
const bulkSize = 1200;

function iceServers(stun: string): RTCIceServer[] {
  if (stun === "") return [];
  const match = /^stun:(\[[0-9a-fA-F:.]+\]|[a-zA-Z0-9.-]{1,253}):(\d{1,5})$/.exec(stun);
  const host = match?.[1];
  const port = Number(match?.[2]);
  if (host && port > 0 && port <= 65535) {
    if (
      host.startsWith("[")
        ? URL.canParse(`http://${host}`)
        : host
            .split(".")
            .every((part) => /^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$/.test(part))
    ) {
      return [{ urls: stun }];
    }
  }
  throw new Error("Invalid RTC STUN configuration");
}

// Big-endian body length, version, generation, UTF-8 SDP. Empty SDP retires
// the generation. TCP reads need not preserve frame boundaries.
function frame(id: number, sdp: string) {
  const data = new TextEncoder().encode(sdp);
  if (data.length > maxSDP) throw new Error("RTC description too large");
  const bytes = new Uint8Array(9 + data.length);
  const view = new DataView(bytes.buffer);
  view.setUint32(0, 5 + data.length);
  bytes[4] = 1;
  view.setUint32(5, id);
  bytes.set(data, 9);
  return bytes;
}

async function* offers(control: Control, signal: AbortSignal) {
  let chunk: Uint8Array = new Uint8Array();
  async function read(size: number) {
    const bytes = new Uint8Array(size);
    let offset = 0;
    while (offset < size) {
      signal.throwIfAborted();
      if (!chunk.length) {
        const next = await control.read();
        if (!next?.length) throw new Error("RTC control closed");
        chunk = next;
      }
      const count = Math.min(size - offset, chunk.length);
      bytes.set(chunk.subarray(0, count), offset);
      offset += count;
      chunk = chunk.subarray(count);
    }
    return bytes;
  }
  while (!signal.aborted) {
    const header = new DataView((await read(9)).buffer);
    const size = header.getUint32(0),
      id = header.getUint32(5);
    if (header.getUint8(4) !== 1 || !id || size < 5 || size > 5 + maxSDP) {
      throw new Error("Invalid RTC frame");
    }
    yield { id, sdp: new TextDecoder("utf-8", { fatal: true }).decode(await read(size - 5)) };
  }
}

function selected(report: RTCStatsReport) {
  const selectedIds = new Set<string>();
  const nominated: string[] = [];
  report.forEach((stat) => {
    if (stat.type === "transport" && stat.selectedCandidatePairId)
      selectedIds.add(stat.selectedCandidatePairId);
    if (
      stat.type === "candidate-pair" &&
      stat.state === "succeeded" &&
      (stat.selected || stat.nominated)
    )
      nominated.push(stat.id);
  });
  const ids = selectedIds.size ? [...selectedIds] : nominated;
  if (ids.length !== 1 || !ids[0]) return null;
  const pair = report.get(ids[0]);
  if (pair?.type !== "candidate-pair" || pair.state !== "succeeded") return null;
  const candidate = report.get(pair.localCandidateId);
  const local = candidate?.candidateType;
  const remote = report.get(pair.remoteCandidateId)?.candidateType;
  const allowed = ["host", "srflx", "prflx"];
  if (local === "relay" || remote === "relay") return "relay";
  if (!allowed.includes(local) || !allowed.includes(remote)) return null;
  const protocol = candidate.protocol;
  const seconds = pair.currentRoundTripTime;
  const ms = typeof seconds === "number" ? Math.round(seconds * 1000) : NaN;
  return {
    local,
    remote,
    protocol: protocol === "udp" || protocol === "tcp" ? protocol : undefined,
    rttMs: Number.isSafeInteger(ms) && ms >= 0 ? ms : undefined,
  };
}

// Scan the signaled candidates only. Absence of srflx says nothing about port reachability.
function candidates(sdp: string) {
  let host = false,
    srflx = false;
  for (const line of sdp.split(/\r?\n/)) {
    if (!line.startsWith("a=candidate:")) continue;
    const [, component, protocol, , address, port, typ, kind] = line.split(/\s+/);
    if (
      component !== "1" ||
      !protocol ||
      !/^(udp|tcp)$/i.test(protocol) ||
      !address ||
      address === "0.0.0.0" ||
      address === "::" ||
      !port ||
      !/^\d{1,5}$/.test(port) ||
      Number(port) < 1 ||
      Number(port) > 65535 ||
      typ !== "typ"
    )
      continue;
    if (kind === "host") host = true;
    if (kind === "srflx") srflx = true;
  }
  return { host, srflx };
}

function wgData(data: Uint8Array) {
  return (
    data.length >= 32 && data.length <= 65535 && data[0] === 4 && !data[1] && !data[2] && !data[3]
  );
}

function start(
  stream: Stream,
  servers: RTCIceServer[],
  sdp: string,
  options: Options,
  reply: (answer: string) => void,
) {
  const started = performance.now();
  const remote = candidates(sdp);
  const summary: Record<string, unknown> = {
    remoteHostSeen: remote.host,
    remoteSrflxSeen: remote.srflx,
  };
  let phase = "negotiation";
  const pc = new RTCPeerConnection({ iceServers: servers });
  let dc: RTCDataChannel | undefined;
  let path: PacketPath | null = null;
  let stopped = false,
    direct = false,
    checking = false;
  const graceMs = Math.min(3000, Math.max(0, options.disconnectGraceMs ?? 1500));
  let deadline: number | undefined;
  let retry: ReturnType<typeof setInterval> | undefined;
  let epoch = 0,
    beforeLoss = 0,
    peerSeq = 0,
    shortRecoveries = 0;
  let bulkProbesSent = 0,
    bulkProbesAcked = 0,
    bulkRttMs: number | undefined;
  let lastBulk = -Infinity,
    lastResponse = -Infinity;
  let bulkTimer: ReturnType<typeof setInterval> | undefined;
  let seq = 0,
    ack = 0,
    tx = 0,
    rx = 0;
  let lastAck = -Infinity,
    remoteReady = -Infinity,
    lastPair = -Infinity;
  let confirmation: { seq: number; pair: Record<string, unknown> } | undefined;
  let timer: ReturnType<typeof setInterval> | undefined;
  let timeout = setTimeout(fail, 30000);
  let gathering: number | undefined;
  function recordGathering(limited: boolean) {
    if (gathering === undefined) return;
    const local = candidates(pc.localDescription?.sdp ?? "");
    Object.assign(summary, {
      localHostSeen: local.host,
      localSrflxSeen: local.srflx,
      gatherMs: Math.round(performance.now() - gathering),
      gatherLimited: limited,
    });
    gathering = undefined;
  }
  let finishGathering: (() => void) | undefined;

  function publish(extra: Record<string, unknown> = {}) {
    options.onStats?.({
      ...summary,
      direct,
      tx,
      rx,
      probes: seq,
      acknowledged: ack,
      paused: deadline !== undefined,
      shortRecoveries,
      bufferedBytes: dc?.bufferedAmount ?? 0,
      bulkProbesSent,
      bulkProbesAcked,
      bulkRttMs,
      ...extra,
    });
  }
  function close() {
    if (stopped) return;
    stopped = true;
    clearInterval(timer);
    clearInterval(retry);
    clearInterval(bulkTimer);
    clearTimeout(timeout);
    finishGathering?.();
    pc.oniceconnectionstatechange =
      pc.onicecandidate =
      pc.onicegatheringstatechange =
      pc.ondatachannel =
      pc.onconnectionstatechange =
        null;
    if (dc) dc.onopen = dc.onclose = dc.onerror = dc.onmessage = null;
    try {
      if (direct) options.onDirect(false);
      if (deadline !== undefined) options.onPause?.(false);
    } finally {
      path?.close();
      dc?.close();
      pc.close();
    }
  }
  function fail() {
    if (stopped) return;
    recordGathering(false);
    publish({
      pathFailure: phase,
      probeDisconnected: direct && phase === "probe",
      direct: false,
      paused: false,
    });
    close();
    reply("");
  }
  function send(bytes: Uint8Array) {
    if (stopped || dc?.readyState !== "open" || dc.bufferedAmount >= 1 << 20) return false;
    try {
      dc.send(bytes.slice());
      return true;
    } catch {
      return false;
    }
  }
  function probe(kind: number, n: number, size = 5) {
    const data = new Uint8Array(size);
    data[0] = kind;
    new DataView(data.buffer).setUint32(1, n);
    return send(data);
  }
  function sendBulk() {
    if (deadline !== undefined || !sendable() || !probe(bulkProbe, bulkProbesSent + 1, bulkSize))
      return;
    bulkProbesSent++;
    lastBulk = performance.now();
  }
  function receiveBulk(bytes: Uint8Array) {
    if (options.bulkProbes !== true || bytes.length !== bulkSize || bytes.subarray(5).some(Boolean))
      return;
    const now = performance.now();
    const n = new DataView(bytes.buffer).getUint32(1);
    if (bytes[0] === bulkProbe && now - lastResponse >= 1000) {
      lastResponse = now;
      probe(bulkAck, n, bulkSize);
    } else if (bytes[0] === bulkAck && n === bulkProbesSent && now - lastBulk < 30000) {
      bulkProbesAcked++;
      bulkRttMs = Math.round(now - lastBulk);
      lastBulk = -Infinity;
    }
  }
  function receive(event: MessageEvent) {
    if (stopped || !path || !(event.data instanceof ArrayBuffer)) return;
    const bytes = new Uint8Array(event.data);
    if (bytes.length === 5) {
      const n = new DataView(bytes.buffer).getUint32(1);
      if (bytes[0] === ping || bytes[0] === ready) {
        const firstReady = bytes[0] === ready && remoteReady === -Infinity;
        if (
          bytes[0] === ready &&
          n > peerSeq &&
          (deadline === undefined || (connected() && lastPair !== -Infinity))
        )
          remoteReady = performance.now();
        peerSeq = Math.max(peerSeq, n);
        probe(pong, n);
        if (
          firstReady &&
          remoteReady !== -Infinity &&
          (!direct || deadline !== undefined) &&
          healthy(remoteReady)
        )
          checkPair(remoteReady);
      } else if (
        bytes[0] === pong &&
        n > beforeLoss &&
        (deadline === undefined || (connected() && lastPair !== -Infinity)) &&
        n > ack &&
        n <= seq &&
        seq - n < 5
      ) {
        const firstAck = lastAck === -Infinity;
        ack = n;
        lastAck = performance.now();
        if (firstAck && healthy(lastAck)) {
          probe(ready, ++seq);
          if (lastAck - remoteReady < stale) checkPair(lastAck);
        }
        if (confirmation && n >= confirmation.seq) {
          const { pair } = confirmation;
          confirmation = undefined;
          if (healthy(lastAck) && lastAck - remoteReady < stale) publish(pair);
        }
      }
    } else if (bytes[0] === bulkProbe || bytes[0] === bulkAck) receiveBulk(bytes);
    else if (wgData(bytes) && path.receive(bytes)) rx += bytes.length;
  }
  function connected() {
    return (
      pc.connectionState === "connected" &&
      (pc.iceConnectionState === "connected" || pc.iceConnectionState === "completed")
    );
  }
  function sendable() {
    return direct && !stopped && !options.signal.aborted;
  }
  function invalidate() {
    // Stats and acknowledgements started before this loss cannot establish recovery.
    epoch++;
    checking = false;
    confirmation = undefined;
    beforeLoss = seq;
    lastAck = remoteReady = lastPair = -Infinity;
  }
  function pause() {
    phase = "ice";
    if (!sendable() || !graceMs) return fail();
    invalidate();
    if (deadline !== undefined) return;
    deadline = performance.now() + graceMs;
    timeout = setTimeout(fail, graceMs);
    retry = setInterval(recheck, 200);
    options.onPause?.(true);
    publish();
  }
  function recheck() {
    if (!sendable() || deadline === undefined) return;
    const now = performance.now();
    if (now >= deadline) return fail();
    if (connected() && lastPair !== -Infinity) probe(healthy(now) ? ready : ping, ++seq);
    checkPair(now);
  }
  function healthy(now: number) {
    return (
      now - lastAck < stale && now - lastPair < stale && connected() && dc?.readyState === "open"
    );
  }
  function poll() {
    if (stopped) return;
    const now = performance.now();
    if (deadline !== undefined) return;
    if (direct && disconnected()) return pause();
    if (direct && (!healthy(now) || now - remoteReady >= stale)) {
      if (pc.connectionState !== "connected") phase = "ice";
      else if (dc?.readyState !== "open") phase = "channel";
      else if (now - lastAck < stale && now - remoteReady < stale) phase = "stats";
      return fail();
    }
    probe(healthy(now) ? ready : ping, ++seq);
    checkPair(now);
  }
  function checkPair(now: number) {
    if (checking || stopped) return;
    checking = true;
    const request = epoch;
    const wasConnected = connected();
    void pc
      .getStats()
      .then((report) => {
        if (stopped || request !== epoch || options.signal.aborted) return;
        checking = false;
        const pair = selected(report);
        if (pair === "relay") {
          phase = "ice";
          return fail();
        }
        if (!pair) {
          lastPair = -Infinity;
          if (direct) pause();
          else publish();
          return;
        }
        // A report requested while disconnected can reveal relay use, but it
        // cannot validate the new path or start its round trip.
        if (deadline !== undefined && (!wasConnected || !connected())) return;
        const firstPair = lastPair === -Infinity;
        lastPair = now;
        const at = performance.now();
        if (deadline !== undefined) {
          if (at >= deadline) return fail();
          if (firstPair) probe(ping, ++seq);
          if (healthy(at) && at - remoteReady < stale) {
            clearTimeout(timeout);
            clearInterval(retry);
            deadline = undefined;
            phase = "probe";
            shortRecoveries++;
            // The resume callback logs the last published path snapshot.
            publish();
            if (stopped) return;
            options.onPause?.(false);
            if (stopped) return;
          }
        }
        if (!direct && healthy(at) && at - remoteReady < stale) {
          clearTimeout(timeout);
          direct = true;
          summary.directMs = Math.round(at - started);
          options.onDirect(true);
          if (stopped) return;
          if (options.bulkProbes === true) {
            sendBulk();
            bulkTimer = setInterval(sendBulk, 30000);
          }
          // Tailcat needs a pong newer than the first direct snapshot. Confirm
          // on that round trip without waiting two stats polling intervals.
          publish(pair);
          confirmation = { seq: ++seq, pair };
          probe(ready, seq);
          return;
        }
        if (!stopped) publish(pair);
      })
      .catch(() => {
        if (stopped || request !== epoch) return;
        phase = "stats";
        fail();
      });
  }
  function attach() {
    if (stopped || path) return;
    phase = "probe";
    try {
      path = stream.openPacketPath((bytes) => {
        if (!sendable() || !wgData(bytes)) return false;
        // A false return hands this packet to DERP. During a short outage let
        // inner TCP retransmit instead of switching paths behind its back.
        if (!send(bytes)) return deadline !== undefined && performance.now() < deadline;
        tx += bytes.length;
        return true;
      });
      if (!path?.setRelayBudget(524288, 32768)) return fail();
      clearTimeout(timeout);
      timeout = setTimeout(fail, 15000);
      timer = setInterval(poll, 1000);
      poll();
    } catch {
      fail();
    }
  }
  function disconnected() {
    return pc.connectionState === "disconnected" || pc.iceConnectionState === "disconnected";
  }
  pc.oniceconnectionstatechange = pc.onconnectionstatechange = () => {
    if (
      [pc.connectionState, pc.iceConnectionState].some(
        (state) => state === "failed" || state === "closed",
      )
    ) {
      phase = "ice";
      return fail();
    }
    if (disconnected()) return pause();
    if (deadline !== undefined && connected()) recheck();
  };
  pc.ondatachannel = ({ channel }) => {
    if (
      stopped ||
      dc ||
      channel.label !== "tailcat-wg-v1" ||
      channel.ordered ||
      channel.maxPacketLifeTime != null ||
      (channel.maxRetransmits !== 0 && channel.maxRetransmits !== 2)
    ) {
      channel.close();
      return;
    }
    dc = channel;
    summary.maxRetransmits = channel.maxRetransmits;
    dc.binaryType = "arraybuffer";
    dc.onclose = dc.onerror = () => {
      phase = "channel";
      fail();
    };
    dc.onmessage = receive;
    dc.onopen = attach;
    if (dc.readyState === "open") attach();
  };
  async function negotiate() {
    await pc.setRemoteDescription({ type: "offer", sdp });
    if (stopped) return;
    const answer = await pc.createAnswer();
    if (stopped) return;
    gathering = performance.now();
    await pc.setLocalDescription(answer);
    if (stopped) return;
    phase = "gather";
    await new Promise<void>((resolve) => {
      let timer: ReturnType<typeof setTimeout> | undefined;
      let elapsed = false;
      const finish = () => {
        clearTimeout(timer);
        pc.onicecandidate = pc.onicegatheringstatechange = null;
        finishGathering = undefined;
        resolve();
      };
      finishGathering = finish;
      const check = () => {
        if (stopped) return;
        if (pc.iceGatheringState === "complete") return finish();
        if (!elapsed) return;
        const local = candidates(pc.localDescription?.sdp ?? "");
        if (local.host || local.srflx) finish();
      };
      pc.onicegatheringstatechange = check;
      if (servers.length) {
        pc.onicecandidate = check;
        timer = setTimeout(() => {
          elapsed = true;
          check();
        }, 2000);
      }
      check();
    });
    if (stopped) return;
    recordGathering(pc.iceGatheringState !== "complete");
    if (!pc.localDescription?.sdp) return fail();
    if (!path) {
      phase = "ice";
      // A stale candidate pair must not consume the whole 30s read-resume budget.
      // Keep the original overall deadline if gathering itself took most of it.
      clearTimeout(timeout);
      timeout = setTimeout(
        fail,
        Math.min(12000, Math.max(0, 30000 - (performance.now() - started))),
      );
    }
    publish();
    reply(pc.localDescription.sdp);
  }
  void negotiate().catch(fail);
  return close;
}

/** Owns the authenticated control stream until abort or control failure.
 * The Go peer paces retries. A new generation always replaces the old one.
 */
export async function managePaths(
  stream: Stream,
  control: Control,
  options: Options,
): Promise<void> {
  const { signal } = options;
  let generation = 0;
  let close: (() => void) | undefined;
  let offerTimeout: ReturnType<typeof setTimeout> | undefined;
  let writing = false;
  let writeTimeout: ReturnType<typeof setTimeout> | undefined;
  const lifetime = new AbortController();
  const stop = () => {
    lifetime.abort();
    close?.();
  };
  // Allow the server's maximum backoff and gathering deadline between offers.
  function awaitOffer() {
    clearTimeout(offerTimeout);
    offerTimeout = setTimeout(stop, 75000);
  }
  signal.addEventListener("abort", stop, { once: true });
  try {
    options.onDirect(false);
    if (signal.aborted) return;
    const servers = iceServers(options.stun);
    const ended = new Promise<void>((resolve) =>
      lifetime.signal.addEventListener("abort", () => resolve(), { once: true }),
    );
    awaitOffer();
    async function consume() {
      for await (const { id, sdp } of offers(control, lifetime.signal)) {
        if (lifetime.signal.aborted) return;
        if (id < generation || (id === generation && sdp)) continue;
        close?.();
        close = undefined;
        generation = id;
        if (!sdp) {
          options.onStats?.({ generation: id, retired: true });
          awaitOffer();
          continue;
        }
        clearTimeout(offerTimeout);
        function reply(answer: string) {
          if (lifetime.signal.aborted || generation !== id) return;
          if (!answer) awaitOffer();
          if (writing) return stop();
          writing = true;
          writeTimeout = setTimeout(stop, stale);
          void (async () => {
            await control.write(frame(id, answer));
            clearTimeout(writeTimeout);
            writing = false;
          })().catch(stop);
        }
        const onStats = (stats: Record<string, unknown>) => {
          if (!lifetime.signal.aborted && generation === id)
            options.onStats?.({ generation: id, ...stats });
        };
        onStats({});
        try {
          close = start(stream, servers, sdp, { ...options, onStats }, reply);
        } catch {
          onStats({ pathFailure: "negotiation" });
          reply("");
        }
      }
    }
    try {
      await Promise.race([consume(), ended]);
    } catch {
      /* Sanitize transport errors. */
    }
    if (!signal.aborted) throw new Error("RTC control stream failed");
  } finally {
    signal.removeEventListener("abort", stop);
    stop();
    clearTimeout(offerTimeout);
    clearTimeout(writeTimeout);
    try {
      close?.();
    } finally {
      control.close();
    }
  }
}

const HIGH = 256 * 1024;
const LOW = 64 * 1024;
const SAMPLE_TTL = 1500;

/** One shared schedule for 16 KiB upload chunks across all streams on a link. */
export class BulkPacer {
  private paused = false;
  private closed = false;
  private pressureUntil = -Infinity;
  private rpcUntil = -Infinity;
  private lastGrant = -Infinity;
  private readonly pending = new Set<(granted: boolean) => void>();
  private timer?: ReturnType<typeof setTimeout>;

  pause(value: boolean) {
    if (this.paused === value) return;
    this.paused = value;
    this.pump();
  }

  sample(bufferedBytes: number, rttMs?: number) {
    const now = performance.now();
    const high = bufferedBytes >= HIGH || (bufferedBytes > LOW && (rttMs ?? 0) >= 250);
    if (high || (bufferedBytes > LOW && now < this.pressureUntil)) {
      if (!this.spacing(now)) this.lastGrant = now;
      this.pressureUntil = now + SAMPLE_TTL;
    } else if (bufferedBytes <= LOW) {
      this.pressureUntil = Math.min(this.pressureUntil, now);
    }
    this.pump();
  }

  interactiveNow() {
    return performance.now() < this.rpcUntil;
  }

  interactive() {
    const now = performance.now();
    if (!this.spacing(now)) this.lastGrant = now;
    this.rpcUntil = now + 200;
    this.pump();
  }

  // Halve the delay every 250 ms after pressure subsides. New samples never
  // move the last grant forward, so continuous RPCs still allow progress.
  private spacing(now: number) {
    const decay = (until: number, ms: number) => {
      const steps = Math.floor(Math.max(0, now - until) / 250);
      return steps >= 5 ? 0 : ms >> steps;
    };
    return Math.max(decay(this.pressureUntil, 64), decay(this.rpcUntil, 32));
  }

  stats() {
    return {
      paused: this.paused,
      spacingMs: this.spacing(performance.now()),
      waiting: this.pending.size,
    };
  }

  wait(signal: AbortSignal): Promise<boolean> {
    if (signal.aborted || this.closed) return Promise.resolve(false);
    return new Promise((resolve) => {
      const cancel = () => finish(false);
      const finish = (granted: boolean) => {
        this.pending.delete(finish);
        signal.removeEventListener("abort", cancel);
        resolve(granted);
      };
      this.pending.add(finish);
      signal.addEventListener("abort", cancel, { once: true });
      this.pump();
    });
  }

  private pump() {
    clearTimeout(this.timer);
    if (this.paused || this.closed) return;
    for (const grant of this.pending) {
      const now = performance.now();
      const delay = this.lastGrant + this.spacing(now) - now;
      if (delay > 0) {
        this.timer = setTimeout(() => this.pump(), Math.ceil(delay));
        return;
      }
      this.lastGrant = now;
      grant(true);
    }
  }

  close() {
    this.closed = true;
    clearTimeout(this.timer);
    for (const finish of this.pending) finish(false);
  }
}

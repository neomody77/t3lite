// A media element can restart at byte zero (no Range header) while the original
// direct reader is still recovering. Do not download a second copy over HTTP.
export class DirectReads {
  private readonly active = new Map<AbortSignal, string>();
  private readonly recent = new Map<string, number>();

  begin(path: string, signal: AbortSignal) {
    this.active.set(signal, path);
  }

  end(signal: AbortSignal) {
    const path = this.active.get(signal);
    if (!path) return;
    this.active.delete(signal);
    this.recent.delete(path);
    if (this.recent.size >= 128) this.recent.delete(this.recent.keys().next().value!);
    this.recent.set(path, performance.now());
  }

  blocksRelay(path: string, range: string | undefined) {
    for (const active of this.active.values()) {
      if (active === path) return true;
    }
    // Protect immediate Range continuations, not unrelated subsequent playback.
    const ended = this.recent.get(path);
    return !!range && ended !== undefined && performance.now() - ended < 30_000;
  }
}

import type { ChannelRequest } from "@t3tools/client-runtime/connection/dataChannel";

import type { BulkPacer } from "./bulkPacer";

export type AssetRequest = ChannelRequest;

const WINDOW = 256 * 1024;
const CHUNK = 16 * 1024;
const IDLE_MS = 60_000;
const MAX_ACTIVE = 4;
const MAX_PENDING = 64;

type Control = Record<string, unknown>;

function invalid(): never {
  throw new Error("Invalid RTC asset frame");
}

function headers(value: unknown): Record<string, string> {
  if (!value || typeof value !== "object" || Array.isArray(value)) invalid();
  const result = new Headers();
  for (const [key, val] of Object.entries(value)) {
    if (typeof val !== "string") invalid();
    result.set(key, val);
  }
  return Object.fromEntries(result);
}

/** A single channel owns the entire queue. Nothing survives a reconnect. */
export class Transfers {
  private readonly active = new Map<number, Transfer>();
  private readonly pending = new Set<Transfer>();
  private closed = false;
  sent = 0;
  received = 0;

  constructor(
    private readonly channel: { send(data: string): void; send(data: ArrayBuffer): void },
    private readonly disconnect: () => void,
    // Tailcat can upgrade again on the same TCP stream with old frames in flight.
    private readonly ids = { last: 0 },
    readonly pacer?: BulkPacer,
  ) {}

  stats() {
    return {
      active: this.active.size,
      queued: this.pending.size,
      bytesSent: this.sent,
      bytesReceived: this.received,
    };
  }

  async request(input: AssetRequest): Promise<Response> {
    if (input.signal.aborted) throw input.signal.reason;
    if (this.closed || this.pending.size >= MAX_PENDING || this.ids.last === 0xffffffff) {
      throw new Error("Direct transfer unavailable");
    }
    if (
      !input.path.startsWith("/") ||
      input.path.startsWith("//") ||
      /[\s#\\]/.test(input.path) ||
      (input.method === "GET" && input.body)
    ) {
      throw new TypeError("Invalid RTC asset request");
    }
    const normalized = headers(input.headers);
    return new Promise((resolve, reject) => {
      const transfer = new Transfer(
        this,
        ++this.ids.last,
        { ...input, headers: normalized },
        resolve,
        reject,
      );
      this.pending.add(transfer);
      this.drain();
    });
  }

  private drain() {
    for (const transfer of this.pending) {
      if (this.closed || this.active.size >= MAX_ACTIVE) break;
      this.pending.delete(transfer);
      this.active.set(transfer.id, transfer);
      transfer.start();
    }
  }

  finish(transfer: Transfer) {
    this.pending.delete(transfer);
    this.active.delete(transfer.id);
    this.drain();
  }

  close() {
    this.closed = true;
    for (const transfer of [...this.active.values(), ...this.pending]) {
      transfer.fail(new Error("Direct connection lost"));
    }
  }

  send(frame: Control | ArrayBuffer) {
    if (this.closed) return;
    try {
      if (frame instanceof ArrayBuffer) this.channel.send(frame);
      else this.channel.send(JSON.stringify(frame));
    } catch {
      this.disconnect();
    }
  }

  receive(frame: Control | ArrayBuffer) {
    const binary = frame instanceof ArrayBuffer;
    if (binary && (frame.byteLength <= 4 || frame.byteLength > CHUNK + 4)) invalid();
    const id = binary ? new DataView(frame).getUint32(0) : frame.id;
    if (typeof id !== "number" || !Number.isInteger(id) || id <= 0 || id > this.ids.last) invalid();
    const transfer = this.active.get(id);
    // A peer can still have frames in flight when a consumer cancels.
    if (!transfer) return;
    if (binary) transfer.data(new Uint8Array(frame, 4));
    else transfer.control(frame);
  }
}

class Transfer {
  private timer?: ReturnType<typeof setTimeout>;
  private started = false;
  private done = false;
  private uploadWait?: AbortController;
  private uploading = false;
  private uploadStarted = false;
  private offset = 0;
  private acknowledged = 0;
  private responded = false;
  private ended = false;
  private controller?: ReadableStreamDefaultController<Uint8Array>;
  private waiting = false;
  private readonly chunks: Uint8Array[] = [];
  private buffered = 0;

  constructor(
    private readonly owner: Transfers,
    readonly id: number,
    private readonly input: AssetRequest,
    private readonly resolve: (response: Response) => void,
    private readonly reject: (reason: unknown) => void,
  ) {
    input.signal.addEventListener("abort", this.abort, { once: true });
    this.touch();
  }

  private abort = () => this.fail(this.input.signal.reason, true);

  private touch() {
    clearTimeout(this.timer);
    this.timer = setTimeout(
      () => this.fail(new DOMException("Direct transfer timed out", "TimeoutError"), true),
      IDLE_MS,
    );
  }

  start() {
    this.started = true;
    this.touch();
    const { method, path, headers, body } = this.input;
    this.owner.send({ type: "request", id: this.id, method, path, headers, size: body?.size ?? 0 });
  }

  private finish() {
    this.done = true;
    this.uploadWait?.abort();
    clearTimeout(this.timer);
    this.input.signal.removeEventListener("abort", this.abort);
    this.owner.finish(this);
  }

  fail(reason: unknown, cancel = false) {
    if (this.done) return;
    this.chunks.length = 0;
    this.controller?.error(reason);
    this.reject(reason);
    if (cancel && this.started && !this.ended) this.owner.send({ type: "cancel", id: this.id });
    if (!this.done) this.finish();
  }

  private async upload() {
    if (this.uploading || this.responded || this.done) return;
    this.uploading = true;
    const body = this.input.body ?? new Blob();
    try {
      while (this.offset < body.size) {
        // Bound unacknowledged data during RPCs even when the transport stalls.
        // A smaller window can leave existing writes above the new limit.
        const limit = this.owner.pacer?.interactiveNow() ? 3 * CHUNK : WINDOW;
        const available = limit - (this.offset - this.acknowledged);
        if (available <= 0) return;
        const slice = body.slice(this.offset, this.offset + Math.min(CHUNK, available));
        const bytes = await slice.arrayBuffer();
        if (this.done || this.responded) return;
        if (bytes.byteLength !== slice.size || !bytes.byteLength) invalid();
        if (this.owner.pacer) {
          this.uploadWait ??= new AbortController();
          const granted = await this.owner.pacer.wait(this.uploadWait.signal);
          if (!granted || this.done || this.responded) return;
        }
        const frame = new ArrayBuffer(bytes.byteLength + 4);
        new DataView(frame).setUint32(0, this.id);
        new Uint8Array(frame, 4).set(new Uint8Array(bytes));
        this.offset += bytes.byteLength;
        this.owner.sent += bytes.byteLength;
        this.owner.send(frame);
        if (this.done) return;
        this.input.onProgress?.(this.offset / body.size);
        if (this.done) return;
      }
      this.owner.send({ type: "end", id: this.id });
    } catch (error) {
      this.fail(error, true);
    } finally {
      this.uploading = false;
    }
  }

  control(frame: Control) {
    this.touch();
    switch (frame.type) {
      case "continue":
        if (this.input.method !== "POST" || this.uploadStarted || this.responded) invalid();
        this.uploadStarted = true;
        void this.upload();
        break;
      case "ack": {
        const bytes = frame.bytes;
        if (
          typeof bytes !== "number" ||
          !Number.isInteger(bytes) ||
          bytes <= 0 ||
          bytes > this.offset - this.acknowledged
        )
          invalid();
        this.acknowledged += bytes;
        if (this.offset < (this.input.body?.size ?? 0)) void this.upload();
        break;
      }
      case "response": {
        const status = frame.status;
        if (
          this.responded ||
          typeof status !== "number" ||
          !Number.isInteger(status) ||
          status < 200 ||
          status > 599
        )
          invalid();
        this.responded = true;
        this.uploadWait?.abort();
        const stream = [204, 205, 304].includes(status)
          ? null
          : new ReadableStream<Uint8Array>(
              {
                start: (controller) => {
                  this.controller = controller;
                },
                pull: () => {
                  this.waiting = true;
                  this.flush();
                },
                cancel: () => this.fail(new DOMException("Cancelled", "AbortError"), true),
              },
              { highWaterMark: 0 },
            );
        const responseHeaders = headers(frame.headers);
        if (stream !== null && responseHeaders["content-encoding"] === "gzip") {
          if (typeof DecompressionStream !== "function") invalid();
          const decompressed = stream.pipeThrough(
            new DecompressionStream("gzip") as unknown as TransformStream<Uint8Array, Uint8Array>,
          );
          delete responseHeaders["content-encoding"];
          delete responseHeaders["content-length"];
          this.resolve(new Response(decompressed, { status, headers: responseHeaders }));
        } else {
          this.resolve(new Response(stream, { status, headers: responseHeaders }));
        }
        break;
      }
      case "end":
        if (!this.responded || this.ended) invalid();
        this.ended = true;
        this.flush();
        break;
      case "cancel":
      case "error":
        this.fail(new Error("Peer stopped direct transfer"));
        break;
      default:
        invalid();
    }
  }

  data(bytes: Uint8Array) {
    if (!this.controller || this.ended || this.buffered + bytes.length > WINDOW) invalid();
    this.touch();
    this.chunks.push(bytes);
    this.buffered += bytes.length;
    this.owner.received += bytes.length;
    this.flush();
  }

  private flush() {
    // HWM zero means pull is driven by a real read, so unconsumed data never earns credit.
    if (this.waiting && this.chunks.length) {
      const chunk = this.chunks.shift()!;
      this.waiting = false;
      this.buffered -= chunk.length;
      this.touch();
      this.controller!.enqueue(chunk);
      this.owner.send({ type: "ack", id: this.id, bytes: chunk.length });
    }
    if (!this.done && this.ended && !this.chunks.length) {
      this.controller?.close();
      this.finish();
    }
  }
}

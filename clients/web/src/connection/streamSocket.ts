import type * as Socket from "effect/socket/Socket";

export type StreamMessage = string | Uint8Array;
export type StreamClose = Pick<CloseEvent, "code" | "reason" | "wasClean">;

/** One already authorized, routed session. Each read yields one complete message or peer close.
 * Writes resolve when the transport has capacity again. Close resolves after graceful shutdown.
 * The opener's signal owns the entire session, including pending reads, writes and late opens.
 */
export interface MessageStream {
  read(): Promise<StreamMessage | StreamClose>;
  write(message: StreamMessage): Promise<void>;
  close(code: number, reason: string): Promise<void>;
}

export interface StreamSocketOptions {
  /** Also limits the size of an individual received message. */
  maxBytes?: number;
  maxMessages?: number;
  closeTimeoutMs?: number;
  onWrite?: (bytes: number) => void;
}

type OpenStream = (signal: AbortSignal) => Promise<MessageStream>;
type Pending = { data: StreamMessage | Blob; size: number };
const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { ignoreBOM: true });
const abnormal: StreamClose = { code: 1006, reason: "", wasClean: false };

/** The URL is display metadata only. Authorization and routing must precede this factory. */
export function makeStreamSocketConstructor(open: OpenStream, options: StreamSocketOptions = {}) {
  const { maxBytes = 1024 * 1024, maxMessages = 256, closeTimeoutMs = 5000 } = options;
  if (
    ![maxBytes, maxMessages, closeTimeoutMs].every((n) => Number.isSafeInteger(n) && n > 0) ||
    closeTimeoutMs > 2147483647
  ) {
    throw new RangeError("Invalid stream socket limits");
  }
  return (url: string, handshake?: Socket.WebSocketConstructorOptions) =>
    new StreamSocket(url, open, handshake, maxBytes, maxMessages, closeTimeoutMs, options.onWrite);
}

class StreamSocket extends EventTarget implements WebSocket {
  readonly CONNECTING = 0;
  readonly OPEN = 1;
  readonly CLOSING = 2;
  readonly CLOSED = 3;
  readonly protocol = "";
  readonly extensions = "";
  binaryType: BinaryType = "blob";
  onopen: WebSocket["onopen"] = null;
  onmessage: WebSocket["onmessage"] = null;
  onerror: WebSocket["onerror"] = null;
  onclose: WebSocket["onclose"] = null;

  private state: WebSocket["readyState"] = this.CONNECTING;
  private bytes = 0;
  private readonly queue: Pending[] = [];
  private readonly controller = new AbortController();
  private stream: MessageStream | undefined;
  private closing?: StreamClose;
  private timer?: ReturnType<typeof setTimeout>;
  private reading = false;
  private paused = false;

  constructor(
    readonly url: string,
    open: OpenStream,
    handshake: Socket.WebSocketConstructorOptions | undefined,
    private readonly maxBytes: number,
    private readonly maxMessages: number,
    private readonly closeTimeoutMs: number,
    private readonly onWrite?: (bytes: number) => void,
  ) {
    super();
    this.addEventListener("open", (event) => this.onopen?.(event));
    this.addEventListener("message", (event) => this.onmessage?.(event as MessageEvent));
    this.addEventListener("error", (event) => this.onerror?.(event));
    this.addEventListener("close", (event) => this.onclose?.(event as CloseEvent));
    queueMicrotask(() => {
      if (this.state !== this.CONNECTING) return;
      // Never silently drop a required handshake header or negotiate a subprotocol here.
      if (handshake !== undefined) {
        this.fail();
        return;
      }
      void this.connect(open);
    });
  }

  get readyState() {
    return this.state;
  }
  get bufferedAmount() {
    return this.bytes;
  }
  get isPaused() {
    return this.paused;
  }

  private async connect(open: OpenStream) {
    try {
      const stream = await open(this.controller.signal);
      if (this.state !== this.CONNECTING) return;
      this.stream = stream;
      this.state = this.OPEN;
      this.dispatchEvent(new Event("open"));
      if (!this.paused) this.resume();
    } catch {
      this.fail();
    }
  }

  // Effect's Socket reader calls these at its high water mark and when drained.
  pause() {
    this.paused = true;
  }
  resume() {
    this.paused = false;
    if (!this.reading && this.state === this.OPEN && this.stream) void this.receive(this.stream);
  }

  private async receive(stream: MessageStream) {
    this.reading = true;
    try {
      while (this.state === this.OPEN && !this.paused) {
        const message = await stream.read();
        if (this.state !== this.OPEN) return;
        if (typeof message !== "string" && !(message instanceof Uint8Array)) {
          this.finish(message, !message.wasClean);
          return;
        }
        let data: string | ArrayBuffer | Blob;
        if (typeof message === "string") {
          if (message.length > this.maxBytes) return this.fail();
          const bytes = encoder.encode(message);
          if (bytes.length > this.maxBytes) return this.fail();
          data = decoder.decode(bytes);
        } else {
          if (message.byteLength > this.maxBytes) return this.fail();
          const copy = new Uint8Array(message);
          data = this.binaryType === "arraybuffer" ? copy.buffer : new Blob([copy]);
        }
        this.dispatchEvent(new MessageEvent("message", { data }));
      }
    } catch {
      if (this.state === this.OPEN) this.fail();
    } finally {
      this.reading = false;
    }
  }

  send(data: string | ArrayBufferLike | Blob | ArrayBufferView) {
    if (this.state === this.CONNECTING)
      throw new DOMException("Socket is connecting", "InvalidStateError");
    if (this.state !== this.OPEN || !this.stream) return;
    const available = this.maxBytes - this.bytes;
    const length =
      typeof data === "string" ? data.length : data instanceof Blob ? data.size : data.byteLength;
    if (this.queue.length >= this.maxMessages || length > available) return this.fail();
    let pending: Pending;
    if (typeof data === "string") {
      const bytes = encoder.encode(data);
      if (bytes.length > available) return this.fail();
      pending = { data: decoder.decode(bytes), size: bytes.length };
    } else if (data instanceof Blob) {
      pending = { data, size: data.size };
    } else {
      const view = ArrayBuffer.isView(data)
        ? new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
        : new Uint8Array(data);
      pending = { data: view.slice(), size: view.byteLength };
    }
    this.bytes += pending.size;
    this.queue.push(pending);
    if (this.queue.length === 1) void this.drain(this.stream);
  }

  private async drain(stream: MessageStream) {
    try {
      while (this.queue.length) {
        const { data, size } = this.queue[0]!;
        const message = data instanceof Blob ? new Uint8Array(await data.arrayBuffer()) : data;
        if (this.controller.signal.aborted) return;
        this.onWrite?.(size);
        await stream.write(message);
        if (this.controller.signal.aborted) return;
        this.queue.shift();
        this.bytes -= size;
      }
      if (this.closing) {
        await stream.close(this.closing.code, this.closing.reason);
        this.finish(this.closing);
      }
    } catch {
      this.fail();
    }
  }

  close(code = 1000, reason = "") {
    if (code !== 1000 && !(Number.isInteger(code) && code >= 3000 && code <= 4999)) {
      throw new DOMException("Invalid close code", "InvalidAccessError");
    }
    const bytes = encoder.encode(reason);
    if (bytes.length > 123) throw new DOMException("Close reason exceeds 123 bytes", "SyntaxError");
    if (this.state >= this.CLOSING) return;
    this.state = this.CLOSING;
    if (!this.stream) {
      this.controller.abort();
      queueMicrotask(() => this.fail());
      return;
    }
    this.closing = { code, reason: decoder.decode(bytes), wasClean: true };
    this.timer = setTimeout(() => this.fail(), this.closeTimeoutMs);
    if (this.queue.length === 0) void this.drain(this.stream);
  }

  private fail() {
    this.finish(abnormal, true);
  }

  private finish(close: StreamClose, error = false) {
    if (this.state === this.CLOSED) return;
    this.state = this.CLOSED;
    clearTimeout(this.timer);
    this.queue.length = 0;
    this.bytes = 0;
    this.stream = undefined;
    this.controller.abort();
    if (error) this.dispatchEvent(new Event("error"));
    this.dispatchEvent(new CloseEvent("close", close));
  }
}

import { Effect } from "effect";
import * as Socket from "effect/socket/Socket";
import { describe, expect, it } from "@effect/vitest";
import { vi } from "vite-plus/test";
import {
  makeStreamSocketConstructor,
  type MessageStream,
  type StreamSocketOptions,
} from "./streamSocket";

const url = "wss://stream.invalid/";
const flushMicrotasks = () => new Promise<void>((resolve) => queueMicrotask(resolve));
const peerClose = { code: 4001, reason: "结束", wasClean: true };

function fixture(options?: StreamSocketOptions) {
  const incoming = Promise.withResolvers<Awaited<ReturnType<MessageStream["read"]>>>();
  const stream = {
    read: vi.fn<MessageStream["read"]>(() => incoming.promise),
    write: vi.fn<MessageStream["write"]>(async () => {}),
    close: vi.fn<MessageStream["close"]>(async () => {}),
  };
  const open = vi.fn(async (_signal: AbortSignal): Promise<MessageStream> => stream);
  const make = makeStreamSocketConstructor(open, options);
  const socket = make(url);
  const events: string[] = [];
  for (const type of ["open", "message", "error", "close"]) {
    socket.addEventListener(type, () => events.push(type));
  }
  const closed = Promise.withResolvers<CloseEvent>();
  socket.onclose = closed.resolve;
  return { socket, stream, open, events, incoming, closed: closed.promise };
}

describe("stream socket", () => {
  it.effect("uses Effect's actual reader, high water mark, writer and scope finalizer", () =>
    Effect.gen(function* () {
      const never = new Promise<never>(() => {});
      const read = vi
        .fn<MessageStream["read"]>(() => never)
        .mockResolvedValueOnce("文")
        .mockResolvedValueOnce(new Uint8Array([0, 255]));
      const write = vi.fn<MessageStream["write"]>(async () => {});
      const close = vi.fn<MessageStream["close"]>(async () => {});
      const make = makeStreamSocketConstructor(async () => ({ read, write, close }));
      yield* Effect.scoped(
        Effect.gen(function* () {
          const client = yield* Socket.makeWebSocket(url, { highWaterMark: 3 }).pipe(
            Effect.provideService(Socket.WebSocketConstructor, make),
          );
          const reader = yield* client.reader;
          yield* Effect.promise(flushMicrotasks);
          expect(read).toHaveBeenCalledTimes(1);
          expect(yield* reader.pull).toEqual(["文"]);
          expect(yield* reader.pull).toEqual([new Uint8Array([0, 255])]);
          const writer = yield* client.writer;
          yield* writer.writeAll(["hi", new Uint8Array([3])]);
        }),
      );
      yield* Effect.promise(flushMicrotasks);
      expect(write.mock.calls).toEqual([["hi"], [new Uint8Array([3])]]);
      expect(close.mock.calls).toEqual([[1000, ""]]);
    }),
  );

  it("opens asynchronously, snapshots views, drains in order and closes once", async () => {
    const { socket, stream, events, closed, open } = fixture();
    const first = Promise.withResolvers<void>();
    stream.write.mockReturnValueOnce(first.promise);
    expect(socket.readyState).toBe(socket.CONNECTING);
    expect(() => socket.send("early")).toThrow(/connecting/);
    await flushMicrotasks();
    const bytes = new Uint8Array([1, 2, 3]);
    socket.send("😀");
    socket.send(new Blob(["ab"]));
    socket.send(bytes.subarray(1, 2));
    bytes.fill(0);
    expect(socket.bufferedAmount).toBe(7);
    socket.close(3001, "完成");
    socket.close();
    socket.send("late");
    expect(socket.readyState).toBe(socket.CLOSING);
    expect(stream.write).toHaveBeenCalledTimes(1);
    expect(stream.close).not.toHaveBeenCalled();
    first.resolve();
    expect(await closed).toMatchObject({ code: 3001, reason: "完成", wasClean: true });
    expect(stream.write.mock.calls).toEqual([
      ["😀"],
      [new Uint8Array([97, 98])],
      [new Uint8Array([2])],
    ]);
    expect(stream.close.mock.calls).toEqual([[3001, "完成"]]);
    expect(socket.bufferedAmount).toBe(0);
    expect(open.mock.calls[0]?.[0].aborted).toBe(true);
    expect(events).toEqual(["open", "close"]);
  });

  it("preserves message boundaries, binaryType, UTF-8 BOM and peer close", async () => {
    const { socket, stream, events, closed } = fixture();
    const data: unknown[] = [];
    socket.onmessage = (event) => {
      data.push(event.data);
      socket.binaryType = "arraybuffer";
    };
    stream.read
      .mockResolvedValueOnce(new Uint8Array([5]))
      .mockResolvedValueOnce(new Uint8Array([1, 2]).subarray(1))
      .mockResolvedValueOnce("\uFEFF中\ud800")
      .mockResolvedValueOnce(peerClose);
    expect(await closed).toMatchObject(peerClose);
    expect(data[0]).toBeInstanceOf(Blob);
    expect(await (data[0] as Blob).arrayBuffer()).toEqual(new Uint8Array([5]).buffer);
    expect(data.slice(1)).toEqual([new Uint8Array([2]).buffer, "\uFEFF中�"]);
    expect(events).toEqual(["open", "message", "message", "message", "close"]);
    expect(stream.close).not.toHaveBeenCalled();
  });

  it.each(["bytes", "messages"])(
    "bounds in-flight %s and ignores late completions",
    async (limit) => {
      const { socket, stream, closed, events, incoming } = fixture({ maxMessages: 2, maxBytes: 4 });
      const pending = Promise.withResolvers<void>();
      stream.write.mockReturnValueOnce(pending.promise);
      await flushMicrotasks();
      if (limit === "bytes") {
        socket.send("中");
        socket.send("é");
      } else {
        socket.send("");
        socket.send("");
        socket.send("");
      }
      expect(await closed).toMatchObject({ code: 1006, wasClean: false });
      incoming.resolve("late");
      pending.resolve();
      await flushMicrotasks();
      expect(stream.write).toHaveBeenCalledTimes(1);
      expect(socket.bufferedAmount).toBe(0);
      expect(events).toEqual(["open", "error", "close"]);
    },
  );

  it("cancels an opening stream and ignores late success", async () => {
    const { socket, open, closed, events, stream } = fixture();
    const pending = Promise.withResolvers<MessageStream>();
    open.mockReturnValueOnce(pending.promise);
    await flushMicrotasks();
    socket.close();
    expect(open.mock.calls[0]?.[0].aborted).toBe(true);
    await closed;
    pending.resolve(stream);
    await flushMicrotasks();
    expect(stream.read).not.toHaveBeenCalled();
    expect(events).toEqual(["error", "close"]);
  });

  it.each(["open", "read", "write", "close"] as const)(
    "terminates on %s rejection without retries",
    async (operation) => {
      const { socket, open, stream, events, closed } = fixture();
      const method = operation === "open" ? open : stream[operation];
      method.mockRejectedValueOnce(new Error("transport failed"));
      await flushMicrotasks();
      if (operation === "write") socket.send("a");
      if (operation === "close") socket.close();
      expect(await closed).toMatchObject({ code: 1006, wasClean: false });
      expect(method).toHaveBeenCalledTimes(1);
      expect(events).toEqual(
        operation === "open" ? ["error", "close"] : ["open", "error", "close"],
      );
    },
  );

  it("reports an unclean peer shutdown once and cancels outstanding writes", async () => {
    const { socket, stream, incoming, closed, events } = fixture();
    const pending = Promise.withResolvers<void>();
    stream.write.mockReturnValueOnce(pending.promise);
    await flushMicrotasks();
    socket.send("first");
    socket.send("queued");
    incoming.resolve({ code: 1006, reason: "", wasClean: false });
    expect(await closed).toMatchObject({ code: 1006, wasClean: false });
    pending.reject(new Error("late failure"));
    await flushMicrotasks();
    expect(stream.write).toHaveBeenCalledTimes(1);
    expect(events).toEqual(["open", "error", "close"]);
  });

  it("rejects an oversized inbound message before delivery", async () => {
    const { incoming, events, closed } = fixture({ maxBytes: 2 });
    incoming.resolve("中");
    await closed;
    expect(events).toEqual(["open", "error", "close"]);
  });

  it("validates close arguments and cancels a stalled drain", async ({ onTestFinished }) => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    onTestFinished(() => {
      vi.useRealTimers();
    });
    const { socket, stream, open, closed } = fixture({ closeTimeoutMs: 5 });
    await flushMicrotasks();
    expect(() => socket.close(1006)).toThrow();
    expect(() => socket.close(3000, "😀".repeat(31))).toThrow();
    stream.write.mockReturnValueOnce(new Promise(() => {}));
    socket.send("a");
    socket.close();
    await vi.advanceTimersByTimeAsync(5);
    expect(await closed).toMatchObject({ code: 1006 });
    expect(open.mock.calls[0]?.[0].aborted).toBe(true);
  });

  it("never discards handshake requirements to open a stream", async () => {
    const open = vi.fn<(signal: AbortSignal) => Promise<MessageStream>>();
    const socket = makeStreamSocketConstructor(open)(url, { headers: { test: "required" } });
    await flushMicrotasks();
    expect(socket.readyState).toBe(socket.CLOSED);
    expect(open).not.toHaveBeenCalled();
  });
});

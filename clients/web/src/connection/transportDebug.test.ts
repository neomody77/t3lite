import type { PreparedConnection } from "@t3tools/client-runtime/connection";
import { primaryReadEnvironment } from "@t3tools/client-runtime/connection/dataChannel";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { startAssetSession } from "../rtc/session";
import { dataChannel } from "./dataChannel";
import { attachRpcChannel, debugRpcSelector } from "./rpcChannel";
import { fetchEnvironment } from "./snapshotChannel";

const direct = vi.hoisted(() => ({
  ready: true,
  request: vi.fn(async () => new Response(null)),
}));
vi.mock("../rtc/tailcat", () => ({
  TailcatTransport: class {
    start() {}
    close() {}
    isReady() {
      return direct.ready;
    }
    canReadSnapshots() {
      return true;
    }
    async waitReady() {
      return false;
    }
    confirmationGraceMs() {
      return 0;
    }
    request = direct.request;
  },
}));

const input = {
  method: "GET" as const,
  path: "/api/assets/private-file/private-ticket",
  headers: {},
  signal: new AbortController().signal,
};
const snapshot = "/api/orchestration/threads/private-thread/history?cursor=private-cursor";
const init = {
  method: "GET",
  credentials: "include" as const,
  [primaryReadEnvironment]: "private-env",
  headers: { "x-t3-orchestration-protocol": "2" },
};
const calls: string[] = [];
let stop: (() => void) | undefined;
beforeEach(() => {
  vi.stubGlobal("location", new URL("https://private-host.test/"));
  vi.stubGlobal("window", {});
  vi.stubGlobal("navigator", {});
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(null)),
  );
  vi.stubEnv("VITE_T3LITE_TRANSPORT_DEBUG", "1");
  vi.stubEnv("VITE_RTC_ASSETS", "tailcat");
  vi.stubEnv("VITE_RTC_SNAPSHOTS", "on");
  vi.spyOn(console, "info").mockImplementation((tag, line) => {
    if (tag === "[T3LiteTransport]") calls.push(line);
  });
});
afterEach(() => {
  stop?.();
  stop = undefined;
  direct.ready = true;
  direct.request.mockClear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
  const output = calls.splice(0);
  expect(output.join("")).not.toContain("private");
});

function events() {
  return calls.map((line) => {
    const { at, evidence, operation, transport, route, bytes, ...extra } = JSON.parse(line);
    expect(new Date(at).toISOString()).toBe(at);
    expect(extra).toEqual({});
    return [evidence, operation, transport, route, bytes];
  });
}

it.each([undefined, "0", "true"])("keeps tracing off for %s", async (value) => {
  vi.stubEnv("VITE_T3LITE_TRANSPORT_DEBUG", value);
  await dataChannel.request("private-env", input);
  expect(fetch).toHaveBeenCalledOnce();
  expect(calls).toEqual([]);
});

it("distinguishes HTTP defaults and new fallback reads from duplicate direct downloads", async () => {
  await dataChannel.request("private-env", {
    ...input,
    path: "http://private-host.test" + input.path,
  });
  stop = startAssetSession("private-env");
  await dataChannel.request("private-env", input);
  direct.ready = false;
  await fetchEnvironment(snapshot, init);
  await expect(dataChannel.request("private-env", input)).rejects.toThrow("paused");
  await dataChannel.request("private-env", { ...input, path: "/api/assets/other/file" });
  await expect(
    dataChannel.request("private-env", { ...input, headers: { range: "bytes=1-" } }),
  ).rejects.toThrow("paused");
  expect(fetch).toHaveBeenCalledTimes(3);
  expect(events()).toEqual([
    ["selection", "download", "http", "default", undefined],
    ["dispatch", "download", "http", "default", undefined],
    ["selection", "download", "8888", "preferred", undefined],
    ["dispatch", "download", "8888", "preferred", undefined],
    ["selection", "snapshot", "https", "fallback", undefined],
    ["dispatch", "snapshot", "https", "fallback", undefined],
    ["selection", "download", "https", "fallback", undefined],
    ["dispatch", "download", "https", "fallback", undefined],
  ]);
});

it("never replays rejected 8888 uploads or snapshots", async () => {
  stop = startAssetSession("private-env");
  const error = new Error("private-error");
  direct.request.mockRejectedValueOnce(error).mockRejectedValueOnce(error);
  await expect(
    dataChannel.request("private-env", {
      ...input,
      method: "POST",
      path: "/api/attachments/upload/private-token",
      body: new Blob(["private-body"]),
    }),
  ).rejects.toBe(error);
  await expect(fetchEnvironment(snapshot, init)).rejects.toBe(error);
  expect(direct.request).toHaveBeenCalledTimes(2);
  expect(fetch).not.toHaveBeenCalled();
  expect(events()).toEqual([
    ["selection", "upload", "8888", "preferred", 12],
    ["dispatch", "upload", "8888", "preferred", 12],
    ["selection", "snapshot", "8888", "preferred", undefined],
    ["dispatch", "snapshot", "8888", "preferred", undefined],
  ]);
});

it("distinguishes XHR setup failure from a single ambiguous fallback send", async () => {
  const error = new Error("private-error");
  const open = vi.fn().mockImplementationOnce(() => {
    throw error;
  });
  const send = vi.fn(() => {
    throw error;
  });
  vi.stubGlobal(
    "XMLHttpRequest",
    class extends EventTarget {
      upload = new EventTarget();
      open = open;
      send = send;
      setRequestHeader() {}
    },
  );
  const upload = {
    ...input,
    method: "POST" as const,
    path: "/api/attachments/upload/private-token",
    body: new Blob(["private-body"]),
  };
  await expect(dataChannel.request("private-env", upload)).rejects.toBe(error);
  stop = startAssetSession("private-env");
  direct.ready = false;
  await expect(dataChannel.request("private-env", upload)).rejects.toBe(error);
  expect(send).toHaveBeenCalledExactlyOnceWith(upload.body);
  expect(direct.request).not.toHaveBeenCalled();
  expect(events()).toEqual([
    ["selection", "upload", "https", "default", 12],
    ["selection", "upload", "https", "fallback", 12],
    ["dispatch", "upload", "https", "fallback", 12],
  ]);
});

const connection = {
  environmentId: "private-env",
  target: { _tag: "PrimaryConnectionTarget" },
  httpAuthorization: null,
  httpBaseUrl: "https://private-host.test/",
  socketUrl: "wss://private-host.test/ws?orchestrationProtocol=2",
} as unknown as PreparedConnection;

it.each(["ws", "wss"])("preserves %s handshake and forwards a failed send once", (transport) => {
  const socketUrl = `${transport}://private-host.test/ws?ticket=private-ticket`;
  const error = new Error("private-error");
  const send = vi.fn(() => {
    throw error;
  });
  const construct = vi.fn(() => ({
    readyState: 1,
    send,
    close: vi.fn(),
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
  }));
  const make = debugRpcSelector(construct)(
    { ...connection, socketUrl },
    new AbortController().signal,
  )!;
  const socket = make(socketUrl, "private-protocol");
  expect(construct).toHaveBeenCalledWith(socketUrl, "private-protocol");
  expect(calls).toHaveLength(1);
  expect(() => socket.send("private文")).toThrow(error);
  expect(send).toHaveBeenCalledExactlyOnceWith("private文");
  expect(events()).toEqual([
    ["selection", "rpc", transport, "default", undefined],
    ["dispatch", "rpc", transport, "default", 10],
  ]);
});

it("counts only the 8890 write that reached the stream before failure", async () => {
  const owner = new AbortController();
  const pending = Promise.withResolvers<void>();
  const write = vi.fn(() => pending.promise);
  const construct = vi.fn();
  attachRpcChannel(
    connection.environmentId,
    () => async () => ({
      write,
      read: () => new Promise<never>(() => {}),
      close: vi.fn(),
    }),
    owner.signal,
  );
  try {
    const make = debugRpcSelector(construct)(connection, owner.signal)!;
    const socket = make(connection.socketUrl);
    await new Promise<void>((resolve) => socket.addEventListener("open", () => resolve()));
    const closed = new Promise<void>((resolve) =>
      socket.addEventListener("close", () => resolve()),
    );
    socket.send("private文");
    socket.send("private-queued");
    pending.reject(new Error("private-error"));
    await closed;
    expect(write).toHaveBeenCalledOnce();
    expect(construct).not.toHaveBeenCalled();
    expect(events()).toEqual([
      ["selection", "rpc", "8890", "preferred", undefined],
      ["dispatch", "rpc", "8890", "preferred", 10],
    ]);
  } finally {
    owner.abort();
  }
});

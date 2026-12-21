import {
  primaryReadEnvironment,
  type EnvironmentRequestInit,
} from "@t3tools/client-runtime/connection/dataChannel";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { dataChannel } from "./dataChannel";
import { fetchEnvironment } from "./snapshotChannel";

const path = "/api/orchestration/threads/t-42/history?cursor=a%2Bb";
const init: EnvironmentRequestInit = {
  method: "GET",
  credentials: "include",
  [primaryReadEnvironment]: "one",
  headers: { "x-t3-orchestration-protocol": "2" },
};

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("routes only explicit primary snapshot reads, leaving other fetch options intact", async () => {
  vi.stubGlobal("location", new URL("https://app.test/"));
  const fallback = vi.fn(async () => new Response("http"));
  vi.stubGlobal("fetch", fallback);
  const read = vi.spyOn(dataChannel, "tryRead").mockResolvedValue(new Response("direct"));
  for (const [url, options] of [
    [path, { ...init, method: "POST" }],
    [path, { ...init, credentials: "omit" }],
    [path, { ...init, headers: { ...init.headers, authorization: "invalid" } }],
    [path, { ...init, headers: {} }],
    ["https://other.test" + path, init],
    ["/api/other", init],
    ["/api/orchestration/threads/a%2Fb", init],
  ] as const) {
    await fetchEnvironment(url, options);
    expect(fallback).toHaveBeenLastCalledWith(url, options);
  }
  expect(read).not.toHaveBeenCalled();
  expect(await (await fetchEnvironment(path, init)).text()).toBe("direct");
  expect(read).toHaveBeenCalledWith("one", expect.objectContaining({ path, method: "GET" }));
  read.mockRejectedValueOnce(new Error("closed"));
  await expect(fetchEnvironment(path, init)).rejects.toThrow("closed");
  expect(fallback).toHaveBeenCalledTimes(7);
});

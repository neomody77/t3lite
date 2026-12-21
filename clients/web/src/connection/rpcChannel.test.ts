import type { PreparedConnection } from "@t3tools/client-runtime/connection";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { attachRpcChannel, selectRpcWebSocket } from "./rpcChannel";

const base = {
  environmentId: "primary",
  target: { _tag: "PrimaryConnectionTarget" },
  httpAuthorization: null,
  httpBaseUrl: "https://app.test/",
  socketUrl:
    "wss://app.test/ws?orchestrationProtocol=2&clientSurface=web&connectionMethod=direct&clientCapabilities=settingsSecretReferences",
} as unknown as PreparedConnection;

afterEach(() => vi.unstubAllGlobals());

it("selects only the same-origin primary cookie session while its lease is alive", () => {
  vi.stubGlobal("location", new URL(base.httpBaseUrl));
  const owner = new AbortController();
  const caller = new AbortController();
  const source = vi.fn(() => vi.fn());
  attachRpcChannel(base.environmentId, source, owner.signal);
  try {
    for (const override of [
      { environmentId: "other" },
      { httpAuthorization: {} },
      { target: { _tag: "RelayConnectionTarget" } },
      { socketUrl: base.socketUrl + "&wsTicket=example" },
      { socketUrl: base.socketUrl + "&clientCapabilities=other" },
      { socketUrl: base.socketUrl.replace("settingsSecretReferences", "unknown") },
      { socketUrl: base.socketUrl + "&orchestrationProtocol=2" },
      { socketUrl: base.socketUrl.replace("app.test", "other.test") },
      { socketUrl: base.socketUrl.replace("/ws?", "/other?") },
      { httpBaseUrl: "https://other.test" },
    ]) {
      expect(
        selectRpcWebSocket({ ...base, ...override } as PreparedConnection, caller.signal),
      ).toBeUndefined();
    }
    expect(source).not.toHaveBeenCalled();
    expect(selectRpcWebSocket(base, caller.signal)).toBeTypeOf("function");
  } finally {
    owner.abort();
  }
  expect(selectRpcWebSocket(base, caller.signal)).toBeUndefined();
});

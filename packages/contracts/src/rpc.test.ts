import { describe, expect, it } from "vite-plus/test";
import * as Exit from "effect/Exit";
import * as Schema from "effect/Schema";

import { AssetCreateUrlResult, AttachmentCreateUploadUrlResult } from "./assets.ts";
import { ORCHESTRATION_V2_WS_METHODS } from "./orchestrationV2.ts";
import { WS_METHODS, WsRpcGroup, WsServerRefreshProvidersRpc } from "./rpc.ts";

describe("WebSocket RPC contracts", () => {
  it("preserves opt-in usage limit refreshes without requiring them for other requests", () => {
    const decode = Schema.decodeUnknownSync(WsServerRefreshProvidersRpc.payloadSchema);
    expect(decode({})).toEqual({});
    expect(decode({ refreshUsageLimits: true })).toEqual({ refreshUsageLimits: true });
    expect(() => decode({ refreshUsageLimits: "true" })).toThrow();
  });

  it("only accepts asset and upload URLs on their own server routes", () => {
    const decodeAsset = Schema.decodeUnknownExit(AssetCreateUrlResult);
    const decodeUpload = Schema.decodeUnknownExit(AttachmentCreateUploadUrlResult);
    const expiresAt = 10_000;

    expect(
      Exit.isSuccess(
        decodeAsset({ relativeUrl: "/api/assets/token.sig/my%20file.png", expiresAt }),
      ),
    ).toBe(true);
    expect(
      Exit.isSuccess(
        decodeUpload({
          relativeUrl: "/api/attachments/upload/token.sig",
          expiresAt,
          attachmentId: "attachment",
        }),
      ),
    ).toBe(true);

    for (const relativeUrl of [
      "data:text/plain,hello",
      "file:///tmp/document",
      "https://other.example/document",
      "//other.example/document",
      "/api/assets/token/../../../other",
    ]) {
      expect(Exit.isFailure(decodeAsset({ relativeUrl, expiresAt }))).toBe(true);
      expect(
        Exit.isFailure(decodeUpload({ relativeUrl, expiresAt, attachmentId: "attachment" })),
      ).toBe(true);
    }
  });

  it("bounds client diagnostics to relative timestamps and enumerated events", () => {
    const rpc = WsRpcGroup.requests.get(WS_METHODS.serverClientDiagnostics);
    if (rpc === undefined) throw new Error("server.clientDiagnostics is not registered");
    const decode = Schema.decodeUnknownExit(rpc.payloadSchema);
    const event = { atMs: 0, event: "connected", route: "wss" };
    const upload = (events: readonly unknown[]) => decode({ action: "upload", events });

    expect(Exit.isSuccess(decode({ action: "wait" }))).toBe(true);
    expect(Exit.isSuccess(decode({ action: "respond" }))).toBe(true);
    expect(Exit.isSuccess(upload(Array(100).fill(event)))).toBe(true);
    expect(Exit.isSuccess(upload([{ ...event, atMs: 900_000 }]))).toBe(true);
    expect(Exit.isFailure(upload(Array(101).fill(event)))).toBe(true);
    expect(Exit.isFailure(decode({ action: "subscribe" }))).toBe(true);
    for (const invalid of [
      { atMs: -1 },
      { atMs: 0.5 },
      { atMs: 900_001 },
      { event: "free text" },
      { route: "wss://example.org" },
    ]) {
      expect(Exit.isFailure(upload([{ ...event, ...invalid }]))).toBe(true);
    }
  });

  it("rejects server-internal commands sent to dispatchCommand", () => {
    const dispatchCommand = WsRpcGroup.requests.get(ORCHESTRATION_V2_WS_METHODS.dispatchCommand);
    if (dispatchCommand === undefined) throw new Error("dispatchCommand is not registered");
    const decode = Schema.decodeUnknownExit(dispatchCommand.payloadSchema);

    expect(
      Exit.isFailure(
        decode({
          type: "checkpoint.rollback.fail",
          commandId: "forged-rollback-failure",
          threadId: "thread-1",
          requestId: "rollback-1",
          message: "Forged failure.",
        }),
      ),
    ).toBe(true);
    expect(
      Exit.isSuccess(
        decode({
          type: "checkpoint.rollback",
          commandId: "rollback-1",
          threadId: "thread-1",
          scopeId: "scope-1",
          checkpointId: "checkpoint-1",
        }),
      ),
    ).toBe(true);
  });

  it("lets the server pick a new worktree's folder", () => {
    const createWorktree = WsRpcGroup.requests.get(WS_METHODS.vcsCreateWorktree);
    if (createWorktree === undefined) throw new Error("vcs.createWorktree is not registered");
    const decode = Schema.decodeUnknownExit(createWorktree.payloadSchema);
    const request = { cwd: "/repo", refName: "main", newRefName: "feature/x" };

    expect(Exit.isSuccess(decode({ ...request, path: null }))).toBe(true);
    expect(Exit.isFailure(decode({ ...request, path: "/repo/.git/hooks" }))).toBe(true);
  });
});

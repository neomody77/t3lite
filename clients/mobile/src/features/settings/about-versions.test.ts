import { describe, expect, it } from "vite-plus/test";

import {
  connectedServerVersion,
  installedAppVersion,
  runningFrontendVersion,
} from "./about-versions";

describe("About versions", () => {
  it("uses the installed binary's version and optional build without inventing a version", () => {
    expect(installedAppVersion({ nativeVersion: "2.3.0", nativeBuild: "1" })).toBe("2.3.0 (1)");
    expect(installedAppVersion({ nativeVersion: "2.3.0", nativeBuild: null })).toBe("2.3.0");
    expect(installedAppVersion({ nativeVersion: null, nativeBuild: "1" })).toBeNull();
    expect(installedAppVersion({ nativeVersion: "", nativeBuild: null })).toBeNull();
  });

  it("identifies the running update and distinguishes embedded, OTA, disabled, and development launches", () => {
    const updateId = "a16abefd-9b96-43b0-9751-a942d674f77d";
    const embedded = {
      isDevelopment: false,
      isEnabled: true,
      isEmbeddedLaunch: true,
      updateId,
    };
    expect(runningFrontendVersion(embedded)).toEqual({ updateId, source: "embedded" });
    expect(runningFrontendVersion({ ...embedded, isEmbeddedLaunch: false })).toEqual({
      updateId,
      source: "ota",
    });
    expect(
      runningFrontendVersion({ ...embedded, isEnabled: false, isEmbeddedLaunch: false }),
    ).toEqual({ updateId: null, source: "embedded" });
    expect(runningFrontendVersion({ ...embedded, isDevelopment: true })).toEqual({
      updateId: null,
      source: "development",
    });
    expect(runningFrontendVersion({ ...embedded, updateId: null })).toEqual({
      updateId: null,
      source: "embedded",
    });
  });

  it("keeps each environment's reported version separate and hides stale versions after disconnect", () => {
    const machines = [
      { enabled: true, phase: "connected", serverVersion: "0.1.0-go" },
      { enabled: true, phase: "connected", serverVersion: "0.1.16" },
      { enabled: true, phase: "offline", serverVersion: "0.1.15" },
      { enabled: false, phase: "connected", serverVersion: "0.1.14" },
      { enabled: true, phase: "backoff", serverVersion: "0.1.13" },
      { enabled: true, phase: "connected", serverVersion: undefined },
    ] as const;
    expect(machines.map(connectedServerVersion)).toEqual([
      { connected: true, version: "0.1.0-go" },
      { connected: true, version: "0.1.16" },
      { connected: false, version: null },
      { connected: false, version: null },
      { connected: false, version: null },
      { connected: true, version: null },
    ]);
  });
});

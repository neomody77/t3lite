import { AuthOrchestrationOperateScope } from "@t3tools/contracts";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  canMaintainEnvironment,
  findEnvironmentUpdate,
  supportsEnvironmentUpdate,
} from "./environment-maintenance";
import { upstreamServerUpdatesEnabled } from "../../lib/coreWorkbench";

afterEach(() => vi.unstubAllGlobals());

describe("environment maintenance access", () => {
  it("requires a connected authenticated session with operate permission", () => {
    const session = {
      authenticated: true,
      auth: {
        policy: "remote-reachable" as const,
        bootstrapMethods: [],
        sessionMethods: [],
        sessionCookieName: "session",
      },
      scopes: [AuthOrchestrationOperateScope],
    };
    expect(canMaintainEnvironment(session, true)).toBe(true);
    expect(canMaintainEnvironment(session, false)).toBe(false);
    expect(canMaintainEnvironment({ ...session, authenticated: false }, true)).toBe(false);
    expect(canMaintainEnvironment({ ...session, scopes: [] }, true)).toBe(false);
    const { scopes: _, ...legacy } = session;
    expect(canMaintainEnvironment(legacy, true)).toBe(false);
    expect(canMaintainEnvironment(null, true)).toBe(false);
  });

  it.each([
    { permissions: ["environment:maintain"], expected: true },
    { permissions: ["providers:manage"], expected: false },
    { permissions: [], expected: false },
  ] as const)(
    "honors exact permissions over legacy scopes: $permissions",
    ({ permissions, expected }) => {
      expect(
        canMaintainEnvironment(
          {
            authenticated: true,
            auth: {
              policy: "remote-reachable",
              bootstrapMethods: [],
              sessionMethods: [],
              sessionCookieName: "session",
              serverUpdateScope: "environment:maintain",
            },
            scopes: ["orchestration:operate"],
            permissions,
          },
          true,
        ),
      ).toBe(expected);
    },
  );
});

describe("t3lite environment release policy", () => {
  it.each(["0.1.0-go", "0.1.16", "1.0.0-nightly.20260923.1", "1.0.0-preview.20260923.1"])(
    "never queries upstream T3 Code releases for %s",
    async (version) => {
      const fetch = vi.fn(async () => Response.json({ tag_name: "v0.1.16" }));
      vi.stubGlobal("fetch", fetch);
      expect(upstreamServerUpdatesEnabled).toBe(false);
      expect(await findEnvironmentUpdate(version, new AbortController().signal)).toBeNull();
      expect(fetch).not.toHaveBeenCalled();
    },
  );

  it.each(["boot-service", "respawn", "desktop-managed"] as const)(
    "does not offer upstream installation even when a server advertises %s",
    (serverSelfUpdate) => {
      expect(supportsEnvironmentUpdate({ serverSelfUpdate, desktopAppUpdate: true })).toBe(false);
    },
  );
});

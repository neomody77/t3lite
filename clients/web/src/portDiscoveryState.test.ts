import {
  CONFIGURED_LOCAL_SERVER_URLS_MAX_ITEMS,
  PREVIEW_URL_MAX_LENGTH,
  EnvironmentId,
  ThreadId,
} from "@t3tools/contracts";
import { describe, expect, it, vi } from "vite-plus/test";

import {
  boundConfiguredLocalServerUrls,
  useDiscoveredPortsState,
  useThreadDiscoveredPorts,
} from "./portDiscoveryState";
import { useEnvironmentQuery } from "./state/query";
import { previewEnvironment } from "./state/preview";

vi.mock("./state/query", () => ({
  useEnvironmentQuery: vi.fn(() => ({ data: null })),
}));
vi.mock("./state/preview", () => ({
  previewEnvironment: {
    discoveredServers: vi.fn(() => {
      throw new Error("Disabled scanner must not create an RPC target");
    }),
  },
}));

it("does not start local-server discovery when a draft becomes a real thread or has configured URLs", () => {
  vi.mocked(useEnvironmentQuery).mockClear();
  vi.mocked(previewEnvironment.discoveredServers).mockClear();
  const environmentId = EnvironmentId.make("scanner-regression-environment");
  const threadId = ThreadId.make("scanner-regression-thread");
  expect(useThreadDiscoveredPorts({ environmentId: null, threadId: null })).toEqual([]);
  expect(useThreadDiscoveredPorts({ environmentId, threadId })).toEqual([]);
  expect(useDiscoveredPortsState(environmentId, ["http://localhost:3000/app"])).toEqual({
    servers: [],
    configuredUrlProbing: false,
  });
  expect(previewEnvironment.discoveredServers).not.toHaveBeenCalled();
  expect(vi.mocked(useEnvironmentQuery).mock.calls).toEqual([[null], [null], [null]]);
});

describe("boundConfiguredLocalServerUrls", () => {
  it("keeps subscription payloads within the discovery RPC bounds", () => {
    const urls = Array.from(
      { length: CONFIGURED_LOCAL_SERVER_URLS_MAX_ITEMS + 1 },
      (_, index) => `http://localhost:${3_000 + index}`,
    );
    urls.unshift(
      "https://example.com",
      "not a URL",
      `http://localhost/${"a".repeat(PREVIEW_URL_MAX_LENGTH)}`,
    );

    const bounded = boundConfiguredLocalServerUrls(urls);

    expect(bounded).toHaveLength(CONFIGURED_LOCAL_SERVER_URLS_MAX_ITEMS);
    expect(bounded.every((url) => url.startsWith("http://localhost:"))).toBe(true);
  });

  it("does not let fragment-only variants crowd out another server", () => {
    const fragments = Array.from(
      { length: CONFIGURED_LOCAL_SERVER_URLS_MAX_ITEMS },
      (_, index) => `http://localhost:3000/docs#section-${index}`,
    );

    expect(boundConfiguredLocalServerUrls([...fragments, "http://localhost:4000/app"])).toEqual([
      "http://localhost:3000/docs#section-0",
      "http://localhost:4000/app",
    ]);
  });
});

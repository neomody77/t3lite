import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { resolveCloudPublicConfig } from "./publicConfig";

vi.mock("expo-constants", () => ({
  default: {
    expoConfig: {
      extra: {},
    },
  },
}));

afterEach(() => {
  vi.unstubAllEnvs();
});

describe("resolveCloudPublicConfig", () => {
  it.each([undefined, "0", "false"])(
    "ignores bundled account credentials unless explicitly enabled (%j)",
    (enabled) => {
      vi.stubEnv("EXPO_PUBLIC_T3_ACCOUNT_ENABLED", enabled);
      const config = resolveCloudPublicConfig({
        clerk: { publishableKey: "pk_test_example", jwtTemplate: "t3-relay" },
        relay: { url: "https://relay.example.test" },
      });
      expect(config.clerk).toEqual({ publishableKey: null, jwtTemplate: null });
      expect(config.relay.url).toBeNull();
    },
  );

  it("accepts secure account configuration only when explicitly enabled", () => {
    vi.stubEnv("EXPO_PUBLIC_T3_ACCOUNT_ENABLED", "1");
    const config = resolveCloudPublicConfig({
      clerk: { publishableKey: "pk_test_example", jwtTemplate: "t3-relay" },
      relay: { url: "https://relay.example.test" },
    });
    expect(config.clerk).toEqual({ publishableKey: "pk_test_example", jwtTemplate: "t3-relay" });
    expect(config.relay.url).toBe("https://relay.example.test");
  });

  it("rejects an insecure relay URL", () => {
    vi.stubEnv("EXPO_PUBLIC_T3_ACCOUNT_ENABLED", "1");
    expect(
      resolveCloudPublicConfig({
        clerk: { publishableKey: "pk_test_example", jwtTemplate: "t3-relay" },
        relay: { url: "http://relay.example.test" },
      }),
    ).toEqual({
      clerk: {
        publishableKey: "pk_test_example",
        jwtTemplate: "t3-relay",
      },
      relay: {
        url: null,
      },
      observability: {
        tracesUrl: null,
        tracesDataset: null,
        tracesToken: null,
      },
    });
  });
});

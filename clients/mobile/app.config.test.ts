import { afterEach, expect, it, vi } from "vite-plus/test";
import { MOBILE_APP_IDENTITIES } from "../../scripts/lib/mobile-app-identity.ts";

// Keep config parsing independent of local env files and build credentials.
vi.mock("../../scripts/lib/public-config.ts", () => ({
  loadRepoEnv: () => ({
    APP_VARIANT: process.env.APP_VARIANT,
    T3CODE_IOS_PERSONAL_TEAM: process.env.T3CODE_IOS_PERSONAL_TEAM,
    T3CODE_IOS_PERSONAL_TEAM_BUNDLE_ID: process.env.T3CODE_IOS_PERSONAL_TEAM_BUNDLE_ID,
    EXPO_PUBLIC_T3_ACCOUNT_ENABLED: process.env.EXPO_PUBLIC_T3_ACCOUNT_ENABLED,
    EXPO_PUBLIC_CLERK_PUBLISHABLE_KEY: "pk_test_example",
    EXPO_PUBLIC_CLERK_JWT_TEMPLATE: "t3-relay",
    T3CODE_RELAY_URL: "https://relay.example.test",
    T3CODE_MOBILE_UPDATES_ENABLED: "1",
    EXPO_UPDATES_ENABLED: "1",
    EXPO_UPDATE_URL: "https://u.expo.dev/upstream-project",
    EAS_PROJECT_ID: "upstream-project",
    T3LITE_UPDATE_URL: process.env.T3LITE_UPDATE_URL,
    T3LITE_UPDATE_ALLOW_LOCAL_HTTP: process.env.T3LITE_UPDATE_ALLOW_LOCAL_HTTP,
    EXPO_PUBLIC_OTLP_TRACES_URL: "https://telemetry.example.test/v1/traces",
    EXPO_PUBLIC_OTLP_TRACES_DATASET: "legacy-dataset",
    EXPO_PUBLIC_OTLP_TRACES_TOKEN: "test-only-token",
  }),
}));

afterEach(() => {
  vi.unstubAllEnvs();
});

async function loadConfig(variant: string | undefined) {
  vi.resetModules();
  vi.stubEnv("APP_VARIANT", variant);
  return (await import("./app.config.ts")).default;
}

it.each([undefined, "0", "1"])(
  "enables T3 Account only by explicit opt-in (%j)",
  async (enabled) => {
    vi.stubEnv("EXPO_PUBLIC_T3_ACCOUNT_ENABLED", enabled);
    const config = await loadConfig("development");
    expect(config.extra?.eas).toBeUndefined();
    expect(config.owner).toBeUndefined();
    expect(config.extra?.observability).toBeUndefined();
    expect(config.updates).toMatchObject({ enabled: false, checkAutomatically: "NEVER" });
    expect(config.updates?.url).toBeUndefined();
    const plugins = config.plugins?.map((plugin) => (Array.isArray(plugin) ? plugin[0] : plugin));
    expect(plugins).not.toContain("expo-observe");
    expect(config.extra?.relay).toEqual({
      url: enabled === "1" ? "https://relay.example.test" : null,
    });
    expect(config.extra?.clerk).toEqual({
      publishableKey: enabled === "1" ? "pk_test_example" : null,
      jwtTemplate: enabled === "1" ? "t3-relay" : null,
    });
  },
);

it.each(["development", "preview", "production"] as const)(
  "enables only an explicit self-hosted feed with a fingerprint (%s)",
  async (variant) => {
    vi.stubEnv("T3LITE_UPDATE_URL", "https://updates.example.test/t3lite-updates");
    vi.stubEnv("MOBILE_VERSION_POLICY", "appVersion");
    const config = await loadConfig(variant);
    const identity = MOBILE_APP_IDENTITIES[variant];
    expect(config.scheme).toBe(identity.scheme);
    expect(config.name).toBe(identity.appName);
    expect(config.android?.package).toBe(identity.androidPackage);
    expect(config.ios?.bundleIdentifier).toBe(identity.iosBundleIdentifier);
    expect(config.updates).toMatchObject({
      enabled: true,
      url: "https://updates.example.test/t3lite-updates",
      checkAutomatically: "NEVER",
      fallbackToCacheTimeout: 0,
      requestHeaders: { "EAS-Client-ID": "", "Expo-Fatal-Error": "" },
    });
    expect(config.runtimeVersion).toEqual({ policy: "fingerprint" });
    expect(config.extra?.eas).toBeUndefined();
  },
);

it.each([
  "http://updates.example.test/feed",
  "http://127.0.0.1:8787/feed",
  "file:///tmp/feed",
  "https://u.expo.dev/project",
  "https://updates.t3.codes/feed",
  "https://user:credential@updates.example.test/feed",
  "https://updates.example.test/feed?token=example",
])("rejects unsafe or official update URL %s", async (url) => {
  vi.stubEnv("T3LITE_UPDATE_URL", url);
  await expect(loadConfig("preview")).rejects.toThrow("T3LITE_UPDATE_URL");
});

it("allows loopback HTTP only with the explicit local test switch", async () => {
  vi.stubEnv("T3LITE_UPDATE_ALLOW_LOCAL_HTTP", "1");
  vi.stubEnv("T3LITE_UPDATE_URL", "http://127.0.0.1:8787/feed");
  expect((await loadConfig("preview")).updates?.url).toBe("http://127.0.0.1:8787/feed");
  vi.stubEnv("T3LITE_UPDATE_URL", "http://192.168.1.2:8787/feed");
  await expect(loadConfig("preview")).rejects.toThrow("T3LITE_UPDATE_URL");
});

it.each(["prod", ""])("rejects APP_VARIANT=%j before selecting production IDs", async (value) => {
  await expect(loadConfig(value)).rejects.toThrow(
    "APP_VARIANT must be development, preview, or production.",
  );
});

it("uses the personal-team bundle ID for its own Keychain and sharing group", async () => {
  vi.stubEnv("T3CODE_IOS_PERSONAL_TEAM", "1");
  vi.stubEnv("T3CODE_IOS_PERSONAL_TEAM_BUNDLE_ID", "cc.shdev.t3lite.personal");
  const config = await loadConfig("development");
  expect(config.ios?.bundleIdentifier).toBe("cc.shdev.t3lite.personal");
  expect(config.ios?.entitlements?.["keychain-access-groups"]).toEqual([
    "$(AppIdentifierPrefix)cc.shdev.t3lite.personal",
  ]);
  expect(config.plugins).toContainEqual([
    "expo-sharing",
    expect.objectContaining({
      ios: expect.objectContaining({
        enabled: false,
        extensionBundleIdentifier: "cc.shdev.t3lite.personal.sharing",
        appGroupId: "group.cc.shdev.t3lite.personal",
      }),
    }),
  ]);
});

it.each([
  [undefined, "cc.shdev.t3lite", "t3lite"],
  ["development", "cc.shdev.t3lite.dev", "t3lite-dev"],
  ["preview", "cc.shdev.t3lite.preview", "t3lite-preview"],
  ["production", "cc.shdev.t3lite", "t3lite"],
])("isolates app identity and storage for APP_VARIANT=%j", async (value, identifier, scheme) => {
  const config = await loadConfig(value);
  expect(config.ios?.bundleIdentifier).toBe(identifier);
  expect(config.android?.package).toBe(identifier);
  expect(config.scheme).toBe(scheme);
  expect(config.slug).toBe("t3lite");
  expect(config.ios?.associatedDomains ?? []).toEqual([]);
  expect(config.android?.intentFilters ?? []).toEqual([]);
  expect(config.ios?.entitlements?.["keychain-access-groups"]).toEqual([
    `$(AppIdentifierPrefix)${identifier}`,
  ]);
  expect(config.plugins).toContainEqual([
    "expo-widgets",
    expect.objectContaining({
      bundleIdentifier: `${identifier}.widgets`,
      groupIdentifier: `group.${identifier}`,
    }),
  ]);
  expect(config.plugins).toContainEqual([
    "expo-sharing",
    expect.objectContaining({
      ios: expect.objectContaining({
        extensionBundleIdentifier: `${identifier}.sharing`,
        appGroupId: `group.${identifier}`,
      }),
    }),
  ]);
});

it.each(["development", "preview", "production"])(
  "uses t3lite launcher, splash and notification assets for %s",
  async (variant) => {
    vi.stubEnv("T3LITE_UPDATE_URL", "https://updates.example.test/t3lite-updates");
    const config = await loadConfig(variant);
    const ios = "../../assets/t3lite/ios-1024.png";
    const android = "../../assets/t3lite/android-adaptive-foreground.png";
    expect(config.ios?.icon).toBe(ios);
    expect(config.android?.adaptiveIcon).toMatchObject({
      foregroundImage: android,
      monochromeImage: "../../assets/t3lite/android-monochrome.png",
    });
    expect(config.plugins).toContainEqual([
      "expo-notifications",
      expect.objectContaining({ icon: "../../assets/t3lite/android-notification-96.png" }),
    ]);
    expect(config.plugins).toContainEqual([
      "expo-splash-screen",
      expect.objectContaining({
        image: ios,
        dark: expect.objectContaining({ image: ios }),
        android: expect.objectContaining({ image: android, dark: { image: android } }),
      }),
    ]);
  },
);

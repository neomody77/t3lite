import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  buildHostedPairingUrl,
  hasHostedPairingRequest,
  isHostedStaticApp,
  readHostedPairingRequest,
} from "./hostedPairing";

describe("hostedPairing", () => {
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.unstubAllGlobals();
  });

  it("reads hosted pairing host and query token parameters", () => {
    const url = new URL("https://app.t3.codes/pair?host=100.64.1.2:3773&token=ABCD1234");

    expect(readHostedPairingRequest(url)).toEqual({
      host: "100.64.1.2:3773",
      token: "ABCD1234",
      label: "",
    });
    expect(hasHostedPairingRequest(url)).toBe(true);
  });

  it("prefers hash tokens so generated hosted links do not put credentials in search params", () => {
    vi.stubEnv("VITE_HOSTED_APP_URL", "https://preview.t3.codes");

    const url = new URL(
      buildHostedPairingUrl({
        host: "https://backend.example.com:3773",
        token: "pairing-token",
        label: "Workstation",
      }),
    );

    expect(url.origin).toBe("https://preview.t3.codes");
    expect(url.pathname).toBe("/pair");
    expect(url.searchParams.get("host")).toBe("https://backend.example.com:3773");
    expect(url.searchParams.get("label")).toBe("Workstation");
    expect(url.searchParams.has("token")).toBe(false);
    expect(url.hash).toBe("#token=pairing-token");
  });

  it("treats native macOS app windows as hosted-static regardless of origin", () => {
    vi.stubGlobal("window", {
      __t3NativeMac: {
        platform: "darwin",
        tailcat: {} as never,
        secrets: {} as never,
        shell: {} as never,
      },
    });
    expect(isHostedStaticApp(new URL("https://app.example.test/"))).toBe(true);
  });

  it("recognizes window.__tshell when window.__t3NativeMac is absent", () => {
    vi.stubGlobal("window", {
      __tshell: {
        platform: "darwin",
        tailcat: {} as never,
        secrets: {} as never,
        shell: {} as never,
      },
    });
    expect(isHostedStaticApp(new URL("https://app.example.test/"))).toBe(true);
  });
});

import { describe, expect, it } from "@effect/vitest";
import * as Schema from "effect/Schema";
import { EnvironmentId } from "@t3tools/contracts";
import {
  TailcatConnectionProfile,
  BearerConnectionRegistration,
  BearerConnectionCredential,
} from "./catalog.ts";
import { BearerConnectionTarget } from "./model.ts";
import {
  ConnectionCatalogDocument,
  EMPTY_CONNECTION_CATALOG_DOCUMENT,
  registerConnectionInCatalog,
} from "../platform/storageDocument.ts";
import {
  isTailcatPairingUrl,
  parseTailcatPairingUrl,
  tailcatAddressFingerprint,
  tailcatConnectionFingerprint,
  tailcatConnectionId,
} from "./tailcat.ts";

const catalogJson = Schema.fromJsonString(ConnectionCatalogDocument);
const encodeCatalog = Schema.encodeSync(catalogJson);
const decodeCatalog = Schema.decodeSync(catalogJson);

const link = (overrides: Record<string, string> = {}) =>
  `t3code://tailcat?${new URLSearchParams({
    v: "1",
    address: "tcCaseSensitiveAbC+/=_-",
    environmentId: "environment-1",
    pairingCode: "once",
    ...overrides,
  })}`;

describe("Tailcat pairing", () => {
  it("preserves opaque address case and encoding and defaults the port", () => {
    expect(parseTailcatPairingUrl(link())).toEqual({
      address: "tcCaseSensitiveAbC+/=_-",
      remotePort: 3773,
      expectedEnvironmentId: "environment-1",
      pairingCode: "once",
    });
    expect(parseTailcatPairingUrl(link({ port: "4242" })).remotePort).toBe(4242);
  });
  it.each(["t3lite", "t3lite-dev", "t3lite-preview", "t3code", "t3code-dev", "t3code-preview"])(
    "accepts %s links without changing the address or pairing code",
    (scheme) => {
      const value = link().replace("t3code:", `${scheme}:`);
      expect(isTailcatPairingUrl(value)).toBe(true);
      expect(parseTailcatPairingUrl(value)).toEqual(parseTailcatPairingUrl(link()));
    },
  );
  it.each([
    "tshell://tailcat",
    "tshell://app/t3lite/tailcat",
    "tshell://open/t3lite-work/tailcat",
    "tshell://t3lite/tailcat",
  ])("accepts %s links without changing the address or pairing code", (prefix) => {
    const query = link().split("?")[1];
    const value = `${prefix}?${query}`;
    expect(isTailcatPairingUrl(value)).toBe(true);
    expect(parseTailcatPairingUrl(value)).toEqual(parseTailcatPairingUrl(link()));
  });
  it.each([
    link().replace("t3code:", "other:"),
    link().replace("t3code:", "t3lite-other:"),
    `tshell://launcher?${link().split("?")[1]}`,
    `tshell://launcher/tailcat?${link().split("?")[1]}`,
    `tshell://app/t3lite/tailcat/extra?${link().split("?")[1]}`,
    `tshell://app/t3lite/other?${link().split("?")[1]}`,
    link({ v: "2" }),
    link({ address: "" }),
    link({ address: "https://wrong.test" }),
    link({ environmentId: "" }),
    link({ pairingCode: "" }),
    link({ port: "0" }),
    link({ port: "65536" }),
    link({ port: "3.5" }),
    link({ extra: "ignored" }),
    `${link()}&address=tcOther`,
    `${link()}#token=hidden`,
    link().replace("//tailcat", "//user@tailcat"),
  ])("rejects malformed or ambiguous links without exposing their secrets", (value) => {
    expect(() => parseTailcatPairingUrl(value)).toThrow(
      "The Tailcat pairing link is invalid or incomplete.",
    );
    try {
      parseTailcatPairingUrl(value);
    } catch (error) {
      expect(String(error)).not.toContain("tcCaseSensitive");
      expect(String(error)).not.toContain("once");
    }
  });
  it("round trips a durable profile without persisting an ephemeral local endpoint or pairing code", () => {
    const environmentId = EnvironmentId.make("environment-1");
    const connectionId = "tailcat:environment-1:3773";
    const document = registerConnectionInCatalog(
      EMPTY_CONNECTION_CATALOG_DOCUMENT,
      new BearerConnectionRegistration({
        target: new BearerConnectionTarget({ connectionId, environmentId, label: "Host" }),
        profile: new TailcatConnectionProfile({
          connectionId,
          environmentId,
          label: "Host",
          remotePort: 3773,
        }),
        credential: new BearerConnectionCredential({ token: "authorized-session" }),
      }),
    );
    const json = encodeCatalog(document);
    expect(json).not.toContain("127.0.0.1");
    expect(json).not.toContain("pairingCode");
    expect(json).not.toContain("tcCaseSensitive");
    const restored = decodeCatalog(json);
    expect(restored.profiles[0]).toEqual(document.profiles[0]);
    expect(restored.credentials[0]?.credential).toEqual(document.credentials[0]?.credential);
  });

  it("derives stable non-secret fingerprints and distinct connection ids per Tailcat address", () => {
    const environmentId = EnvironmentId.make("environment-1");
    const addrA = "tcRegionOneSecretCapability";
    const addrB = "tcRegionTwoSecretCapability";
    const fpA = tailcatAddressFingerprint(addrA);
    const fpB = tailcatAddressFingerprint(addrB);
    expect(fpA).toMatch(/^[0-9a-f]{16}$/);
    expect(fpA).toBe(tailcatAddressFingerprint(addrA));
    expect(fpA).not.toBe(fpB);
    expect(fpA).not.toContain("Secret");
    const idA = tailcatConnectionId(environmentId, 3773, addrA);
    const idB = tailcatConnectionId(environmentId, 3773, addrB);
    expect(idA).not.toBe(idB);
    expect(idA).not.toContain(addrA);
    expect(tailcatConnectionFingerprint(idA)).toBe(fpA);
    expect(tailcatConnectionFingerprint("tailcat:environment-1:3773")).toBeNull();
  });
});

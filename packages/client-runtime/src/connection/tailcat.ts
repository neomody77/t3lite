import { EnvironmentId } from "@t3tools/contracts";
import * as Schema from "effect/Schema";
import { msg } from "gt-i18n";
import { translatableDetail } from "../errors/translatable.ts";
import { ConnectionBlockedError } from "./model.ts";

export interface TailcatPairingInput {
  readonly address: string;
  readonly remotePort: number;
  readonly expectedEnvironmentId: EnvironmentId;
  readonly pairingCode: string;
}

const decodeEnvironmentId = Schema.decodeUnknownSync(EnvironmentId);

const invalidLink = () =>
  new ConnectionBlockedError({
    reason: "configuration",
    ...translatableDetail(
      msg("The Tailcat pairing link is invalid or incomplete. Create a new link on the host."),
    ),
  });

const TSHELL_RESERVED_HOSTS = new Set(["launcher", "install", "app", "open", "tailcat"]);
const APP_ID_PATH_TAILCAT = /^\/[a-z0-9][a-z0-9-]{0,47}\/tailcat\/?$/i;
const APP_ID_HOST = /^[a-z0-9][a-z0-9-]{0,47}$/i;

function isSupportedTailcatUrlLocation(url: URL): boolean {
  if (/^t3(?:code|lite)(?:-dev|-preview)?:$/.test(url.protocol)) {
    return url.hostname === "tailcat" && (url.pathname === "" || url.pathname === "/");
  }
  if (url.protocol !== "tshell:") {
    return false;
  }
  if (url.hostname === "tailcat") {
    return url.pathname === "" || url.pathname === "/";
  }
  if (url.hostname === "app" || url.hostname === "open") {
    return APP_ID_PATH_TAILCAT.test(url.pathname);
  }
  return (
    APP_ID_HOST.test(url.hostname) &&
    !TSHELL_RESERVED_HOSTS.has(url.hostname) &&
    /^\/tailcat\/?$/i.test(url.pathname)
  );
}

export function isTailcatPairingUrl(value: string): boolean {
  try {
    return isSupportedTailcatUrlLocation(new URL(value.trim()));
  } catch {
    return false;
  }
}

/**
 * Deterministic, non-secret 16-hex-char fingerprint for a Tailcat address so
 * multiple distinct Tailcat routes for the same environment and port coexist
 * without embedding any substring of the secret capability address.
 */
export function tailcatAddressFingerprint(address: string): string {
  const bytes = new TextEncoder().encode(address);
  let h1 = 0x811c9dc5;
  let h2 = 0x01000193;
  for (const byte of bytes) {
    h1 ^= byte;
    h1 = Math.imul(h1, 0x01000193);
    h2 ^= byte;
    h2 = Math.imul(h2, 0x85ebca6b);
  }
  return (h1 >>> 0).toString(16).padStart(8, "0") + (h2 >>> 0).toString(16).padStart(8, "0");
}

export function tailcatConnectionId(
  environmentId: EnvironmentId,
  remotePort: number,
  address: string,
): string {
  return `tailcat:${environmentId}:${remotePort}:${tailcatAddressFingerprint(address)}`;
}

export function tailcatConnectionFingerprint(connectionId: string): string | null {
  const match = /^tailcat:[^:]+:\d+:([0-9a-f]{8,})$/.exec(connectionId);
  return match?.[1] ?? null;
}

export function parseTailcatPairingUrl(value: string): TailcatPairingInput {
  try {
    const url = new URL(value.trim());
    if (
      !isSupportedTailcatUrlLocation(url) ||
      url.hash !== "" ||
      url.username !== "" ||
      !url.href.startsWith(`${url.protocol}//${url.host}`) ||
      url.port !== ""
    )
      throw invalidLink();
    const allowed = new Set(["v", "address", "port", "environmentId", "pairingCode"]);
    for (const key of url.searchParams.keys()) {
      if (!allowed.has(key) || url.searchParams.getAll(key).length !== 1) throw invalidLink();
    }
    if (url.searchParams.get("v") !== "1") throw invalidLink();
    const address = url.searchParams.get("address") ?? "";
    // The address is opaque, case sensitive and secret. Never parse it as a URL hostname.
    if (!/^tc[A-Za-z0-9+/_=.-]+$/.test(address) || address.length > 16384) throw invalidLink();
    const portText = url.searchParams.get("port") ?? "3773";
    if (!/^[0-9]{1,5}$/.test(portText)) throw invalidLink();
    const remotePort = Number(portText);
    if (remotePort < 1 || remotePort > 65535) throw invalidLink();
    const expectedEnvironmentId = decodeEnvironmentId(url.searchParams.get("environmentId"));
    const pairingCode = url.searchParams.get("pairingCode") ?? "";
    if (
      pairingCode.trim() !== pairingCode ||
      !pairingCode ||
      pairingCode.length > 4096 ||
      /[\s\u0000-\u001f]/.test(pairingCode)
    )
      throw invalidLink();
    return { address, remotePort, expectedEnvironmentId, pairingCode };
  } catch {
    throw invalidLink();
  }
}

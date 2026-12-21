import { ClientCapabilities } from "@t3tools/client-runtime/platform";
import {
  ConnectionBlockedError,
  ConnectionTransientError,
} from "@t3tools/client-runtime/connection";
import * as KeyedLock from "@t3tools/shared/KeyedLock";
import * as Effect from "effect/Effect";
import { msg } from "gt-react";

import { m } from "../i18n/messages";
import type { NativeMacBridge } from "./nativeMacBridge";

const connectionKey = (connectionId: string) =>
  Array.from(connectionId, (character) => character.codePointAt(0)!.toString(16)).join("-");

export const tailcatAddressKey = (connectionId: string) =>
  `t3.tailcat.address.${connectionKey(connectionId)}`;

export const tailcatIdentityKey = (connectionId: string) =>
  `t3.tailcat.node-identity.${connectionKey(connectionId)}`;

const storageError = () =>
  new ConnectionBlockedError({
    reason: "configuration",
    detail: m(
      msg("Could not access the saved Tailcat credentials. Check local app storage and try again."),
    ),
  });

const transportError = () =>
  new ConnectionTransientError({
    reason: "remote-unavailable",
    detail: m(
      msg("Could not open the Tailcat connection. Check the host and network, then try again."),
    ),
  });

function normalizeLoopbackHttpBaseUrl(rawUrl: string): string | null {
  try {
    const url = new URL(rawUrl);
    if (
      url.protocol !== "http:" ||
      url.hostname !== "127.0.0.1" ||
      url.port === "" ||
      (url.pathname !== "" && url.pathname !== "/") ||
      url.search !== "" ||
      url.hash !== "" ||
      url.username !== ""
    ) {
      return null;
    }
    const normalized = `${url.protocol}//${url.host}/`;
    return url.href === normalized || url.href === `${url.protocol}//${url.host}`
      ? normalized
      : null;
  } catch {
    return null;
  }
}

export interface NativeTailcatPathStatus {
  readonly kind: "connecting" | "direct" | "relay" | "unknown";
  readonly latencyMs?: number;
}

const nativeTailcatRoutePaths = new Map<
  string,
  {
    readonly environmentId: string;
    readonly handle: string;
    status: NativeTailcatPathStatus;
  }
>();
const nativeTailcatListeners = new Set<() => void>();

const PATH_KIND_RANK: Record<NativeTailcatPathStatus["kind"], number> = {
  direct: 3,
  relay: 2,
  connecting: 1,
  unknown: 0,
};

export function extractTailcatEnvironmentId(connectionId: string): string | null {
  const match = /^tailcat:([^:]+):/.exec(connectionId);
  return match?.[1] ?? null;
}

function notifyNativeTailcatListeners(): void {
  for (const listener of nativeTailcatListeners) listener();
}

function latencyBucket(latencyMs: number | undefined): number | null {
  if (typeof latencyMs !== "number" || !Number.isFinite(latencyMs) || latencyMs < 0) {
    return null;
  }
  return latencyMs < 1 ? -1 : Math.round(latencyMs);
}

function setNativeTailcatPath(
  connectionId: string,
  environmentId: string,
  handle: string,
  next: NativeTailcatPathStatus,
): void {
  const current = nativeTailcatRoutePaths.get(connectionId);
  if (current !== undefined && current.handle !== handle) return;
  if (
    current &&
    current.status.kind === next.kind &&
    latencyBucket(current.status.latencyMs) === latencyBucket(next.latencyMs)
  ) {
    return;
  }
  nativeTailcatRoutePaths.set(connectionId, { environmentId, handle, status: next });
  notifyNativeTailcatListeners();
}

function clearNativeTailcatPath(connectionId: string, handle: string): void {
  const current = nativeTailcatRoutePaths.get(connectionId);
  if (!current || current.handle !== handle) return;
  nativeTailcatRoutePaths.delete(connectionId);
  notifyNativeTailcatListeners();
}

export function subscribeNativeTailcatPath(listener: () => void): () => void {
  nativeTailcatListeners.add(listener);
  return () => {
    nativeTailcatListeners.delete(listener);
  };
}

export function getNativeTailcatPath(
  environmentId: string | null | undefined,
  activeConnectionId?: string | null,
): NativeTailcatPathStatus | null {
  if (!environmentId) return null;
  if (activeConnectionId) {
    const exact = nativeTailcatRoutePaths.get(activeConnectionId);
    if (exact && exact.environmentId === environmentId) {
      return exact.status;
    }
  }
  let best: NativeTailcatPathStatus | null = null;
  for (const entry of nativeTailcatRoutePaths.values()) {
    if (entry.environmentId !== environmentId) continue;
    if (best === null || PATH_KIND_RANK[entry.status.kind] > PATH_KIND_RANK[best.kind]) {
      best = entry.status;
    }
  }
  return best;
}

export const makeNativeMacTailcatGateway = Effect.fn("web.nativeMacTailcat.makeGateway")(
  function* (bridge: NativeMacBridge) {
    const locks = yield* KeyedLock.make<string>();
    const transports = new Map<
      string,
      {
        readonly address: string;
        readonly remotePort: number;
        readonly handle: string;
        readonly httpBaseUrl: string;
        readonly stopMonitor: () => void;
        users: number;
        valid: boolean;
      }
    >();

    const startPathMonitor = (
      connectionId: string,
      environmentId: string | null,
      handle: string,
    ): (() => void) => {
      if (!environmentId) return () => {};
      setNativeTailcatPath(connectionId, environmentId, handle, { kind: "connecting" });

      let stopped = false;
      let inFlight = false;
      let attempt = 0;
      let timer: ReturnType<typeof setTimeout> | undefined;

      const clearTimer = () => {
        if (timer !== undefined) {
          clearTimeout(timer);
          timer = undefined;
        }
      };

      const isHidden = () => typeof document !== "undefined" && document.hidden;

      const scheduleNext = (kind: NativeTailcatPathStatus["kind"]) => {
        clearTimer();
        if (stopped || isHidden()) return;
        let delayMs = 15_000;
        if (kind !== "direct") {
          if (attempt === 1) delayMs = 2_500;
          else if (attempt === 2) delayMs = 6_000;
        }
        timer = setTimeout(() => {
          void probe();
        }, delayMs);
      };

      const probe = async () => {
        if (stopped || inFlight || isHidden()) return;
        inFlight = true;
        attempt++;
        let kind: NativeTailcatPathStatus["kind"] = "unknown";
        let latencyMs: number | undefined;
        try {
          const result = await bridge.tailcat.path(handle);
          if (result.kind === "direct" || result.kind === "relay") {
            kind = result.kind;
          }
          if (
            typeof result.latencyMs === "number" &&
            Number.isFinite(result.latencyMs) &&
            result.latencyMs >= 0
          ) {
            latencyMs = result.latencyMs;
          }
        } catch {
          // Keep status non-fatal; native errors may contain capability strings.
        } finally {
          inFlight = false;
        }
        if (stopped) return;
        setNativeTailcatPath(
          connectionId,
          environmentId,
          handle,
          latencyMs === undefined ? { kind } : { kind, latencyMs },
        );
        scheduleNext(kind);
      };

      const onVisibilityChange = () => {
        if (stopped) return;
        if (isHidden()) {
          clearTimer();
        } else {
          void probe();
        }
      };

      if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
        document.addEventListener("visibilitychange", onVisibilityChange);
      }
      void probe();

      return () => {
        if (stopped) return;
        stopped = true;
        clearTimer();
        if (typeof document !== "undefined" && typeof document.removeEventListener === "function") {
          document.removeEventListener("visibilitychange", onVisibilityChange);
        }
        clearNativeTailcatPath(connectionId, handle);
      };
    };

    yield* Effect.acquireRelease(
      Effect.sync(() =>
        bridge.tailcat.onHandlesClosed((handles) => {
          const closed = new Set(handles);
          for (const [id, transport] of transports) {
            if (closed.size > 0 && !closed.has(transport.handle)) continue;
            transport.valid = false;
            transport.stopMonitor();
            transports.delete(id);
          }
        }),
      ),
      (unsubscribe) =>
        Effect.sync(() => {
          unsubscribe();
          for (const [id, transport] of transports) {
            transport.valid = false;
            transport.stopMonitor();
            transports.delete(id);
          }
        }),
    );

    const resolveIdentity = Effect.fn("web.nativeMacTailcat.identity")(function* (
      connectionId: string,
    ) {
      const key = tailcatIdentityKey(connectionId);
      const saved = yield* Effect.tryPromise({
        try: () => bridge.secrets.getItem(key),
        catch: storageError,
      });
      if (saved) return saved;
      const created = yield* Effect.tryPromise({
        try: () => bridge.tailcat.createIdentity(),
        catch: storageError,
      });
      if (!created) return yield* storageError();
      yield* Effect.tryPromise({
        try: () => bridge.secrets.setItem(key, created),
        catch: storageError,
      });
      return created;
    });

    return ClientCapabilities.TailcatGateway.of({
      open: Effect.fn("ClientCapabilities.TailcatGateway.open")((input) =>
        Effect.uninterruptibleMask((restore) =>
          locks
            .withLock(
              input.connectionId,
              Effect.gen(function* () {
                const address =
                  input.address ??
                  (yield* Effect.tryPromise({
                    try: () => bridge.secrets.getItem(tailcatAddressKey(input.connectionId)),
                    catch: storageError,
                  }));
                if (!address) {
                  return yield* new ConnectionBlockedError({
                    reason: "configuration",
                    detail: m(
                      msg("The saved Tailcat address is unavailable. Pair this environment again."),
                    ),
                  });
                }

                let shared = transports.get(input.connectionId);
                if (shared && shared.valid) {
                  const stillOpen = yield* Effect.tryPromise({
                    try: () => bridge.tailcat.isHandleOpen(shared!.handle),
                    catch: () => false,
                  }).pipe(Effect.orElseSucceed(() => false));
                  if (!stillOpen) {
                    shared.valid = false;
                    shared.stopMonitor();
                    transports.delete(input.connectionId);
                    shared = undefined;
                  }
                }
                if (
                  shared &&
                  (shared.address !== address || shared.remotePort !== input.remotePort)
                ) {
                  return yield* transportError();
                }

                if (!shared) {
                  const identity = yield* resolveIdentity(input.connectionId);
                  const opened = yield* Effect.tryPromise({
                    try: () => bridge.tailcat.open(address, input.remotePort, identity),
                    catch: transportError,
                  });
                  const normalizedUrl = normalizeLoopbackHttpBaseUrl(opened.httpBaseUrl);
                  if (!normalizedUrl || !opened.handle) {
                    if (opened.handle) {
                      yield* Effect.tryPromise({
                        try: () => bridge.tailcat.close(opened.handle),
                        catch: transportError,
                      }).pipe(Effect.ignore);
                    }
                    return yield* transportError();
                  }
                  const environmentId = extractTailcatEnvironmentId(input.connectionId);
                  shared = {
                    handle: opened.handle,
                    httpBaseUrl: normalizedUrl,
                    address,
                    remotePort: input.remotePort,
                    stopMonitor: startPathMonitor(input.connectionId, environmentId, opened.handle),
                    users: 0,
                    valid: true,
                  };
                  transports.set(input.connectionId, shared);
                }

                shared.users++;
                const current = shared;
                let released = false;
                const close = locks.withLock(
                  input.connectionId,
                  Effect.suspend(() => {
                    if (released) return Effect.void;
                    released = true;
                    if (--current.users > 0 || !current.valid) return Effect.void;
                    current.valid = false;
                    current.stopMonitor();
                    if (transports.get(input.connectionId) === current) {
                      transports.delete(input.connectionId);
                    }
                    return Effect.tryPromise({
                      try: () => bridge.tailcat.close(current.handle),
                      catch: transportError,
                    }).pipe(Effect.ignore);
                  }),
                );
                return { httpBaseUrl: current.httpBaseUrl, close };
              }),
            )
            .pipe(
              Effect.flatMap((lease) =>
                restore(Effect.succeed(lease)).pipe(
                  Effect.onExit((exit) => (exit._tag === "Success" ? Effect.void : lease.close)),
                ),
              ),
            ),
        ),
      ),
      saveAddress: Effect.fn("ClientCapabilities.TailcatGateway.saveAddress")(
        (connectionId, address) =>
          Effect.tryPromise({
            try: () => bridge.secrets.setItem(tailcatAddressKey(connectionId), address),
            catch: storageError,
          }),
      ),
      removeAddress: Effect.fn("ClientCapabilities.TailcatGateway.removeAddress")(
        (connectionId) =>
          Effect.forEach(
            [tailcatAddressKey(connectionId), tailcatIdentityKey(connectionId)],
            (key) =>
              Effect.tryPromise({
                try: () => bridge.secrets.removeItem(key),
                catch: () => undefined,
              }).pipe(Effect.ignore),
            { discard: true },
          ),
      ),
      describeAddress: Effect.fn("ClientCapabilities.TailcatGateway.describeAddress")(
        (address) =>
          Effect.tryPromise({
            try: () => bridge.tailcat.describeAddress(address),
            catch: () => null,
          }).pipe(Effect.orElseSucceed(() => null)),
      ),
    });
  },
);

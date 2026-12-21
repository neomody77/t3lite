import { ClientCapabilities } from "@t3tools/client-runtime/platform";
import {
  ConnectionBlockedError,
  ConnectionTransientError,
} from "@t3tools/client-runtime/connection";
import * as KeyedLock from "@t3tools/shared/KeyedLock";
import * as Effect from "effect/Effect";
import { msg } from "gt-react-native";
import { m } from "../i18n/messages";
import type { MobileSecureStorage } from "../persistence/mobile-secure-storage";

import type { T3TailcatModule } from "../../modules/t3-tailcat";
import { tailcatProbes } from "./transport-debug";
export type TailcatNativeModule = T3TailcatModule;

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
      msg(
        "Could not access the Tailcat credentials in secure storage. Unlock the device and try again.",
      ),
    ),
  });
const transportError = () =>
  new ConnectionTransientError({
    reason: "remote-unavailable",
    detail: m(
      msg("Could not open the Tailcat connection. Check the host and network, then try again."),
    ),
  });

export const makeTailcatGateway = Effect.fn("mobile.tailcat.makeGateway")(function* (
  native: TailcatNativeModule | null,
  storage: MobileSecureStorage["Service"],
) {
  const locks = yield* KeyedLock.make<string>();
  const transports = new Map<
    string,
    {
      readonly address: string;
      readonly remotePort: number;
      readonly handle: string;
      readonly httpBaseUrl: string;
      users: number;
      valid: boolean;
    }
  >();
  if (native?.isHandleOpen && native.addListener) {
    yield* Effect.acquireRelease(
      Effect.sync(() =>
        native.addListener!("onHandlesClosed", ({ handles }) => {
          const closed = new Set(handles);
          for (const [id, transport] of transports) {
            if (!closed.has(transport.handle)) continue;
            transport.valid = false;
            transports.delete(id);
          }
        }),
      ),
      (subscription) => Effect.sync(() => subscription.remove()),
    );
  }

  const identity = Effect.fn("mobile.tailcat.identity")(function* (connectionId: string) {
    const key = tailcatIdentityKey(connectionId);
    const saved = yield* storage.getItem(key).pipe(Effect.mapError(storageError));
    if (saved) return saved;
    const created = yield* Effect.tryPromise({
      try: () => native!.createIdentity(),
      catch: storageError,
    });
    if (!created) return yield* storageError();
    // Retain the legacy global identity; sharing it across peer clients would recreate native collisions.
    yield* storage.setItem(key, created).pipe(Effect.mapError(storageError));
    return created;
  });

  return ClientCapabilities.TailcatGateway.of({
    open: Effect.fn("ClientCapabilities.TailcatGateway.open")((input) =>
      Effect.uninterruptibleMask((restore) =>
        locks
          .withLock(
            input.connectionId,
            Effect.gen(function* () {
              if (native === null)
                return yield* new ConnectionBlockedError({
                  reason: "unsupported",
                  detail: m(
                    msg(
                      "Tailcat is unavailable in this app build. Install a build with the Tailcat native module.",
                    ),
                  ),
                });
              const address =
                input.address ??
                (yield* storage
                  .getItem(tailcatAddressKey(input.connectionId))
                  .pipe(Effect.mapError(storageError)));
              if (!address)
                return yield* new ConnectionBlockedError({
                  reason: "configuration",
                  detail: m(
                    msg("The saved Tailcat address is unavailable. Pair this environment again."),
                  ),
                });
              let shared = transports.get(input.connectionId);
              if (shared && (!shared.valid || native.isHandleOpen?.(shared.handle) === false)) {
                shared.valid = false;
                transports.delete(input.connectionId);
                shared = undefined;
              }
              if (shared && (shared.address !== address || shared.remotePort !== input.remotePort))
                return yield* transportError();
              if (!shared) {
                const key = yield* identity(input.connectionId);
                const opened = yield* Effect.tryPromise({
                  try: () => native.open(address, input.remotePort, key),
                  catch: transportError,
                });
                const valid = (() => {
                  try {
                    const url = new URL(opened.httpBaseUrl);
                    return (
                      url.protocol === "http:" &&
                      url.hostname === "127.0.0.1" &&
                      url.port !== "" &&
                      (url.pathname === "" || url.pathname === "/") &&
                      url.search === "" &&
                      url.hash === "" &&
                      url.username === "" &&
                      url.href.startsWith(`${url.protocol}//${url.host}/`)
                    );
                  } catch {
                    return false;
                  }
                })();
                if (!valid || !opened.handle || native.isHandleOpen?.(opened.handle) === false) {
                  yield* Effect.tryPromise({
                    try: () => native.close(opened.handle),
                    catch: transportError,
                  }).pipe(Effect.ignore);
                  return yield* transportError();
                }
                shared = {
                  ...opened,
                  address,
                  remotePort: input.remotePort,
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
                  if (transports.get(input.connectionId) === current)
                    transports.delete(input.connectionId);
                  return Effect.tryPromise({
                    try: () => native.close(current.handle),
                    catch: transportError,
                  }).pipe(Effect.ignore);
                }),
              );
              tailcatProbes?.set(close, {
                valid: () => !released && current.valid,
                path: () => native.path(current.handle),
              });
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
        storage
          .setItem(tailcatAddressKey(connectionId), address)
          .pipe(Effect.mapError(storageError)),
    ),
    removeAddress: Effect.fn("ClientCapabilities.TailcatGateway.removeAddress")((connectionId) =>
      Effect.forEach(
        [tailcatAddressKey(connectionId), tailcatIdentityKey(connectionId)],
        (key) => storage.removeItem(key).pipe(Effect.ignore),
        { discard: true },
      ),
    ),
  });
});

import { describe, expect, it } from "@effect/vitest";
import * as Deferred from "effect/Deferred";
import * as Fiber from "effect/Fiber";
import * as Effect from "effect/Effect";
import {
  makeTailcatGateway,
  tailcatAddressKey,
  tailcatIdentityKey,
  type TailcatNativeModule,
} from "./tailcat-gateway";
import type { BackgroundConnectionState } from "../../modules/t3-tailcat";
import type { MobileSecureStorage } from "../persistence/mobile-secure-storage";

function setup(native: TailcatNativeModule | null) {
  const values = new Map<string, string>();
  const storage: MobileSecureStorage["Service"] = {
    getItem: (key) => Effect.sync(() => values.get(key) ?? null),
    setItem: (key, value) =>
      Effect.sync(() => {
        values.set(key, value);
      }),
    removeItem: (key) =>
      Effect.sync(() => {
        values.delete(key);
      }),
  };
  return { values, storage, gateway: makeTailcatGateway(native, storage) };
}

describe("Tailcat native gateway", () => {
  it.effect(
    "shares concurrent pairing/runtime leases and isolates stable identities between connections",
    () =>
      Effect.gen(function* () {
        let identities = 0;
        const opens: Array<{ handle: string; identity: string }> = [];
        const closed: string[] = [];
        const native: TailcatNativeModule = {
          createIdentity: async () => `identity-${++identities}`,
          open: async (_address, _port, identity) => {
            const handle = `handle-${opens.length + 1}`;
            opens.push({ handle, identity });
            return { handle, httpBaseUrl: `http://127.0.0.1:${4100 + opens.length}` };
          },
          close: async (handle) => {
            closed.push(handle);
          },
          path: async () => ({ kind: "unknown" }),
        };
        const memory = setup(native);
        memory.values.set("t3.tailcat.node-identity", "legacy-identity");
        const gateway = yield* memory.gateway;
        yield* gateway.saveAddress("host-a", "tcHostA");
        const leases = yield* Effect.all(
          [
            gateway.open({ connectionId: "host-a", remotePort: 3773, address: "tcHostA" }),
            gateway.open({ connectionId: "host-a", remotePort: 3773 }),
            gateway.open({ connectionId: "host-b", remotePort: 3773, address: "tcHostB" }),
          ],
          { concurrency: "unbounded" },
        );
        expect(identities).toBe(2);
        expect(opens).toHaveLength(2);
        expect(new Set(opens.map((open) => open.identity)).size).toBe(2);
        expect(leases[0].httpBaseUrl).toBe(leases[1].httpBaseUrl);
        expect(leases[2].httpBaseUrl).not.toBe(leases[0].httpBaseUrl);
        expect(
          (yield* gateway
            .open({ connectionId: "host-a", remotePort: 3773, address: "tcDifferentAddress" })
            .pipe(Effect.result))._tag,
        ).toBe("Failure");
        expect(opens).toHaveLength(2);
        yield* leases[0].close;
        yield* leases[0].close;
        expect(closed).toEqual([]);
        yield* leases[2].close;
        expect(closed).toHaveLength(1);
        yield* leases[1].close;
        expect(closed).toHaveLength(2);
        expect(memory.values.get(tailcatIdentityKey("host-a"))).toBeTruthy();
        const restored = yield* makeTailcatGateway(native, memory.storage);
        const reopened = yield* restored.open({ connectionId: "host-a", remotePort: 3773 });
        expect(identities).toBe(2);
        yield* reopened.close;
        yield* gateway.removeAddress("host-a");
        expect(memory.values.has(tailcatIdentityKey("host-a"))).toBe(false);
        expect(memory.values.has(tailcatIdentityKey("host-b"))).toBe(true);
        expect(memory.values.get("t3.tailcat.node-identity")).toBe("legacy-identity");
      }),
  );

  it.effect.each([true, false])(
    "reopens drained handles with event delivered=%s and ignores late releases from the old generation",
    (deliverEvent) =>
      Effect.gen(function* () {
        type ClosedListener = (event: { readonly handles: readonly string[] }) => void;
        let onClosed: ClosedListener | undefined;
        let opens = 0;
        const alive = new Set<string>();
        const closed: string[] = [];
        const native: TailcatNativeModule = {
          createIdentity: async () => "stable-identity",
          open: async () => {
            const handle = `handle-${++opens}`;
            alive.add(handle);
            return { handle, httpBaseUrl: `http://127.0.0.1:${4200 + opens}` };
          },
          close: async (handle) => {
            alive.delete(handle);
            closed.push(handle);
          },
          isHandleOpen: (handle) => alive.has(handle),
          path: async () => ({ kind: "unknown" }),
          addListener: (
            _event: "onHandlesClosed" | "onBackgroundConnectionState",
            listener: ClosedListener | ((state: BackgroundConnectionState) => void),
          ) => {
            onClosed = listener as ClosedListener;
            return {
              remove: () => {
                onClosed = undefined;
              },
            };
          },
        };
        const gateway = yield* setup(native).gateway;
        const input = { connectionId: "host", remotePort: 3773, address: "tcHost" };
        const old = yield* gateway.open(input);
        const foregroundStop = yield* gateway.open(input);
        expect(foregroundStop.httpBaseUrl).toBe(old.httpBaseUrl);
        yield* foregroundStop.close;
        alive.delete("handle-1");
        if (deliverEvent) onClosed!({ handles: ["handle-1"] });
        const fresh = yield* gateway.open(input);
        expect(fresh.httpBaseUrl).not.toBe(old.httpBaseUrl);
        yield* old.close;
        onClosed!({ handles: ["handle-1"] });
        const another = yield* gateway.open(input);
        expect(another.httpBaseUrl).toBe(fresh.httpBaseUrl);
        expect(opens).toBe(2);
        expect(closed).toEqual([]);
        yield* fresh.close;
        expect(closed).toEqual([]);
        yield* another.close;
        expect(closed).toEqual(["handle-2"]);
      }),
  );

  it.effect("closes a late native acquisition when its owner was cancelled", () =>
    Effect.gen(function* () {
      const started = yield* Deferred.make<void>();
      let finishOpen: (connection: { handle: string; httpBaseUrl: string }) => void = () => {
        throw new Error("Native open has not started");
      };
      const closed: string[] = [];
      const native: TailcatNativeModule = {
        createIdentity: async () => "identity",
        open: () =>
          new Promise((resolve) => {
            finishOpen = resolve;
            Deferred.doneUnsafe(started, Effect.void);
          }),
        close: async (handle) => {
          closed.push(handle);
        },
        path: async () => ({ kind: "unknown" }),
      };
      const gateway = yield* setup(native).gateway;
      const opening = yield* gateway
        .open({ connectionId: "host", remotePort: 3773, address: "tcHost" })
        .pipe(Effect.forkChild);
      yield* Deferred.await(started);
      opening.interruptUnsafe();
      finishOpen({ handle: "late", httpBaseUrl: "http://127.0.0.1:4300" });
      yield* Fiber.await(opening);
      expect(closed).toEqual(["late"]);
    }),
  );

  it.effect(
    "persists only identity and address in secure storage and reopens with a fresh port",
    () =>
      Effect.gen(function* () {
        let identities = 0;
        let opens = 0;
        const closed: string[] = [];
        const native: TailcatNativeModule = {
          createIdentity: async () => {
            identities++;
            return "private-node-key";
          },
          open: async (address, port, identity) => {
            expect(address).toBe("tcCaseSensitiveAbC");
            expect(port).toBe(3773);
            expect(identity).toBe("private-node-key");
            opens++;
            return { handle: String(opens), httpBaseUrl: `http://127.0.0.1:${4000 + opens}` };
          },
          close: async (handle) => {
            closed.push(handle);
          },
          path: async () => ({ kind: "unknown" }),
        };
        const memory = setup(native);
        const gateway = yield* memory.gateway;
        yield* gateway.saveAddress("tailcat:host:3773", "tcCaseSensitiveAbC");
        const first = yield* gateway.open({ connectionId: "tailcat:host:3773", remotePort: 3773 });
        yield* first.close;
        yield* first.close;
        const restarted = yield* makeTailcatGateway(native, memory.storage);
        const second = yield* restarted.open({
          connectionId: "tailcat:host:3773",
          remotePort: 3773,
        });
        expect(first.httpBaseUrl).toBe("http://127.0.0.1:4001");
        expect(second.httpBaseUrl).toBe("http://127.0.0.1:4002");
        yield* second.close;
        expect(identities).toBe(1);
        expect(closed).toEqual(["1", "2"]);
        expect(memory.values.get(tailcatAddressKey("tailcat:host:3773"))).toBe(
          "tcCaseSensitiveAbC",
        );
        expect([...memory.values.values()].some((value) => value.includes("127.0.0.1"))).toBe(
          false,
        );
        yield* gateway.removeAddress("tailcat:host:3773");
        expect(memory.values.has(tailcatAddressKey("tailcat:host:3773"))).toBe(false);
      }),
  );
  it.effect("reports an unavailable native module before touching identity storage", () =>
    Effect.gen(function* () {
      const memory = setup(null);
      const gateway = yield* memory.gateway;
      const result = yield* gateway
        .open({ connectionId: "tailcat:host:3773", remotePort: 3773, address: "tcSecret" })
        .pipe(Effect.result);
      expect(result._tag).toBe("Failure");
      if (result._tag === "Failure") {
        expect(result.failure.reason).toBe("unsupported");
        expect(result.failure.message).not.toContain("tcSecret");
      }
      expect(memory.values.size).toBe(0);
    }),
  );
  it.effect(
    "closes a native handle that returns an invalid proxy address and redacts native errors",
    () =>
      Effect.gen(function* () {
        const closed: string[] = [];
        const native: TailcatNativeModule = {
          createIdentity: async () => "private-key",
          open: async () => ({ handle: "invalid", httpBaseUrl: "http://remote.test:4000" }),
          close: async (handle) => {
            closed.push(handle);
          },
          path: async () => ({ kind: "unknown" }),
        };
        const gateway = yield* setup(native).gateway;
        const result = yield* gateway
          .open({ connectionId: "id", remotePort: 3773, address: "tcSecret" })
          .pipe(Effect.result);
        expect(result._tag).toBe("Failure");
        expect(closed).toEqual(["invalid"]);
        const failing = yield* setup({
          ...native,
          open: async () => {
            throw new Error("failed tcSecret private-key");
          },
        }).gateway;
        const failure = yield* failing
          .open({ connectionId: "id", remotePort: 3773, address: "tcSecret" })
          .pipe(Effect.result);
        if (failure._tag === "Failure") {
          expect(failure.failure.message).not.toContain("tcSecret");
          expect(failure.failure.message).not.toContain("private-key");
        }
      }),
  );
});

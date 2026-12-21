import { afterEach, expect, it, vi } from "vite-plus/test";
import { EnvironmentId, ThreadId, type ScopedThreadRef } from "@t3tools/contracts";
import { Atom } from "effect/reactivity";
import { appAtomRegistry } from "../../state/atom-registry";
import { waitForThreadShell } from "./threadForkNavigation";

vi.mock("../../state/atom-registry", async () => {
  const { AtomRegistry } = await import("effect/reactivity");
  return { appAtomRegistry: AtomRegistry.make() };
});
const shells = Atom.make<ReadonlyArray<ScopedThreadRef>>([]);
vi.mock("../../state/threads", () => ({
  environmentThreadShells: {
    threadShellAtom: (ref: ScopedThreadRef) =>
      Atom.make(
        (get) =>
          get(shells).find(
            (row) => row.threadId === ref.threadId && row.environmentId === ref.environmentId,
          ) ?? null,
      ),
  },
}));
const target = { environmentId: EnvironmentId.make("local"), threadId: ThreadId.make("side") };

afterEach(() => {
  appAtomRegistry.set(shells, []);
  vi.useRealTimers();
});

it("keeps waiting after two seconds and opens only the confirmed fork in its own environment", async () => {
  vi.useFakeTimers();
  const ready = waitForThreadShell(target);
  appAtomRegistry.set(shells, [{ ...target, environmentId: EnvironmentId.make("other") }]);
  await vi.advanceTimersByTimeAsync(2_500);
  appAtomRegistry.set(shells, [target]);
  await vi.advanceTimersByTimeAsync(0);
  await expect(ready).resolves.toBe(true);
});

it("bounds the wait for a missing shell", async () => {
  vi.useFakeTimers();
  const ready = waitForThreadShell(target);
  await vi.advanceTimersByTimeAsync(10_000);
  await expect(ready).resolves.toBe(false);
});

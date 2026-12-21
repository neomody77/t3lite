import { EnvironmentId } from "@t3tools/contracts";
import { AsyncResult, AtomRegistry } from "effect/reactivity";
import { describe, expect, it, vi } from "vite-plus/test";

import {
  environmentReleaseCheckAtom,
  releaseCheckError,
  releaseCheckValue,
} from "./environmentUpdateCheck";

describe("t3lite environmentReleaseCheckAtom", () => {
  it("does not describe an outdated server or fetch upstream releases", async () => {
    const registry = AtomRegistry.make();
    const atom = environmentReleaseCheckAtom(EnvironmentId.make("t3lite-go"));
    const readServerVersion = vi.fn(async () => "0.1.0-go");
    const fetch = vi.fn(() => {
      throw new Error("upstream lookup must not run");
    });
    vi.stubGlobal("fetch", fetch);
    const result = Promise.withResolvers<unknown>();
    const unsubscribe = registry.subscribe(atom, (value) => {
      if (AsyncResult.isSuccess(value) && !value.waiting) result.resolve(value.value);
    });
    try {
      registry.set(atom, readServerVersion);
      expect(await result.promise).toBeNull();
      expect(readServerVersion).not.toHaveBeenCalled();
      expect(fetch).not.toHaveBeenCalled();
      expect(releaseCheckValue(registry.get(atom))).toBeNull();
      expect(releaseCheckError(registry.get(atom))).toBeNull();
    } finally {
      unsubscribe();
      registry.dispose();
      vi.unstubAllGlobals();
    }
  });
});

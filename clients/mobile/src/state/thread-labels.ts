import type { EnvironmentId, ThreadId } from "@t3tools/contracts";
import { Atom } from "effect/reactivity";
import { appAtomRegistry } from "./atom-registry";

export interface ThreadLabelsTarget {
  readonly environmentId: EnvironmentId;
  readonly id?: ThreadId;
}

export const threadLabelsTargetAtom = Atom.make<ThreadLabelsTarget | null>(null);

export function openThreadLabelFilters(environmentId: EnvironmentId) {
  appAtomRegistry.set(threadLabelsTargetAtom, { environmentId });
}

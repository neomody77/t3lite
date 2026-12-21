import {
  resolveComposerDispatchMode,
  type ActiveTurnComposerAction,
} from "@t3tools/client-runtime/state/composer-dispatch";

export type FollowUpBehavior = Extract<ActiveTurnComposerAction, "queue" | "steer">;

export const DEFAULT_FOLLOW_UP_BEHAVIOR: FollowUpBehavior = "steer";

// A starting turn can accept a parked steer; only the capability gate should force Queue.
export function resolveFollowUpAction(input: {
  readonly running: boolean;
  readonly canSteer: boolean;
  readonly followUpBehavior: ActiveTurnComposerAction;
}): ActiveTurnComposerAction | null {
  const mode = resolveComposerDispatchMode({
    running: input.running,
    canSteer: input.canSteer,
    activeTurnDefault: input.followUpBehavior,
    alternateModifier: false,
  });
  return mode === "auto" ? null : mode;
}

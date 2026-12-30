import { useAtomMount } from "@effect/atom-react";

import { foregroundThreadSyncAtom } from "../state/threads";

export function ForegroundThreadSync() {
  useAtomMount(foregroundThreadSyncAtom);
  return null;
}

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { resolve } from "node:path";
import {
  OrchestrationV2ShellSnapshot,
  OrchestrationV2ShellStreamItem,
} from "../../../../packages/contracts/src/index.ts";
import { applyShellStreamEvents } from "../../../../packages/client-runtime/src/state/shellReducer.ts";

const require = createRequire(resolve("package.json"));
const Schema = await import(require.resolve("effect/Schema"));
const decodeItem = Schema.decodeUnknownSync(Schema.toCodecJson(OrchestrationV2ShellStreamItem));
const decodeSnapshot = Schema.decodeUnknownSync(Schema.toCodecJson(OrchestrationV2ShellSnapshot));
const { items, snapshot } = JSON.parse(readFileSync(0, "utf8"));
const [initial, ...events] = items.map((item) => decodeItem(item));
assert.equal(initial.kind, "snapshot");
const isChild = (thread) => thread.id === "side-chat";
assert.equal(initial.snapshot.threads.some(isChild), false);
const live = applyShellStreamEvents(initial.snapshot, events.filter((item) => item.kind !== "synchronized"));
const fresh = decodeSnapshot(snapshot);
assert.equal(live.snapshotSequence, fresh.snapshotSequence);
const child = live.threads.find(isChild);
assert.ok(child, "side chat missing from reduced shell");
assert.deepEqual(child, fresh.threads.find(isChild));
assert.equal(child.lineage.parentThreadId, "shell-thread");
assert.equal(child.lineage.sideChat, true);
assert.equal(child.forkedFrom, null);
assert.equal(child.status, "idle");
assert.equal(child.latestRunId, null);
assert.equal(child.activeRunId, null);
assert.equal(child.latestVisibleMessage, null);

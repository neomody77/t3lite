import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import { OrchestrationV2Checkpoint, OrchestrationV2CheckpointScope, OrchestrationV2TurnItem, OrchestrationV2DomainEvent } from '../../../packages/contracts/src/orchestrationV2.ts';
import { OrchestrationGetTurnDiffResult, OrchestrationGetFullThreadDiffResult } from '../../../packages/contracts/src/checkpointDiff.ts';

const require = createRequire(new URL('../../../packages/contracts/package.json', import.meta.url));
const Schema = await import(pathToFileURL(require.resolve('effect/Schema')).href);
const fixtures = JSON.parse(await readFile(process.argv[2], 'utf8'));
const entries = [
  ['checkpoint', OrchestrationV2Checkpoint],
  ['baseline', OrchestrationV2Checkpoint],
  ['turnDiff', OrchestrationGetTurnDiffResult],
  ['fullThreadDiff', OrchestrationGetFullThreadDiffResult],
];
if (fixtures.scope) entries.push(['scope', OrchestrationV2CheckpointScope]);
if (fixtures.checkpointItem) entries.push(['checkpointItem', OrchestrationV2TurnItem]);
for (const [index, event] of (fixtures.checkpointEvents ?? []).entries()) {
  const name = `checkpointEvent${index}`;
  fixtures[name] = event;
  entries.push([name, OrchestrationV2DomainEvent]);
}
for (const [name, schema] of entries) {
  try {
    const codec = Schema.toCodecJson(schema);
    const decoded = Schema.decodeUnknownSync(codec)(fixtures[name]);
    const roundTrip = Schema.encodeSync(codec)(decoded);
    if (roundTrip.threadId !== fixtures[name].threadId) throw new Error('threadId did not round-trip');
  } catch (error) {
    console.error(`${name}: ${String(error.message).slice(0, 2000)}`);
    process.exit(1);
  }
}
console.log(`PASS: original Schema.toCodecJson decoded and encoded ${entries.length} checkpoint/diff/projection values.`);

import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
const require=createRequire(resolve(process.cwd(),'package.json'));
const Schema=await import(require.resolve('effect/Schema'));
const C=await import(pathToFileURL(resolve('../../packages/contracts/src/index.ts')));
const reducer=await import(pathToFileURL(resolve('../../packages/client-runtime/src/state/shellReducer.ts')));
const f=JSON.parse(readFileSync(process.argv[2],'utf8'));
const decode=schema=>Schema.decodeUnknownSync(Schema.toCodecJson(schema));
let shell=decode(C.OrchestrationV2ShellSnapshot)(f.httpSnapshot);
assert.equal(decode(C.OrchestrationV2ShellStreamItem)({kind:'snapshot-required'}).kind,'snapshot-required');
let marker=false;
for(const raw of f.items){
 const item=decode(C.OrchestrationV2ShellStreamItem)(raw);
 if(item.kind==='snapshot')shell=item.snapshot;
 else if(item.kind==='synchronized')marker=true;
 else shell=reducer.applyShellStreamEvents(shell,[item]);
}
assert.ok(marker,'recovery must complete with synchronized');
assert.equal(shell.snapshotSequence,f.latest);
assert.equal(shell.threads.length,1);
assert.equal(shell.threads[0].id,'shell-thread');
assert.equal(shell.threads[0].title,f.title);
assert.deepEqual(shell.projects.map(p=>p.id),['shell-project']);
console.log('PASS original JSON codecs and shared shell reducer preserve fresh HTTP/socket recovery');

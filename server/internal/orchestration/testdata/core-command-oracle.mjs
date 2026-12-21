import assert from 'node:assert/strict';
import {readFileSync,writeFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
const require=createRequire(resolve(process.cwd(),'package.json'));
const Schema=await import(require.resolve('effect/Schema'));
const DateTime=await import(require.resolve('effect/DateTime'));
const C=await import(pathToFileURL(resolve('../../packages/contracts/src/index.ts')));
const ordering=await import(new URL('./QueuedRunOrder.ts', import.meta.url).href);
const rpc=C.WsRpcGroup.requests.get('orchestration.dispatchCommand');
assert.ok(rpc);
const decode=(schema,value)=>Schema.decodeUnknownSync(Schema.toCodecJson(schema))(value);
const stable=(schema,value)=>{const codec=Schema.toCodecJson(schema);const decoded=Schema.decodeUnknownSync(codec)(value);const encoded=Schema.encodeSync(codec)(decoded);assert.deepEqual(Schema.encodeSync(codec)(Schema.decodeUnknownSync(codec)(encoded)),encoded);return decoded;};
const fixtures=JSON.parse(readFileSync(process.argv[2],'utf8'));
const results=[];
for(const fixture of fixtures){
 if(fixture.command)stable(rpc.payloadSchema,fixture.command);
 if(fixture.error){stable(rpc.errorSchema,fixture.error);assert.equal(fixture.error._tag,'OrchestrationV2DispatchCommandError');assert.equal(fixture.error.commandId,fixture.command.commandId);assert.equal(fixture.error.commandType,fixture.command.type);}
 else if(fixture.ack)stable(rpc.successSchema,fixture.ack);
 if(fixture.projection){
  const p=decode(C.OrchestrationV2ThreadProjection,fixture.projection);
  for(const key of ['runs','attempts','nodes','subagents','providerSessions','providerThreads','providerTurns','runtimeRequests','messages','plans','turnItems','checkpointScopes','checkpoints','contextHandoffs','contextTransfers','visibleTurnItems'])assert.equal(p[key].length,fixture.projection[key].length,`${key}: decoder dropped a persisted row`);
  assert.deepEqual(p.messages.map(x=>[x.role,x.text]),fixture.projection.messages.map(x=>[x.role,x.text]));
  stable(C.OrchestrationV2ThreadProjection,fixture.projection);
  if(fixture.queueOrder){
   const native={...fixture.projection,runs:fixture.projection.runs.map(run=>({...run,requestedAt:DateTime.makeUnsafe(run.requestedAt)}))};
   assert.deepEqual(ordering.queuedRunsInDeliveryOrder(native).map(x=>x.id),fixture.queueOrder,'Go delivery order differs from actual original TS policy');
  }
 }
 results.push({type:fixture.command?.type??'projection',result:fixture.error?'typed-error':'PASS',inputDecoded:!!fixture.command,projectionDecoded:!!fixture.projection});
}
writeFileSync(process.argv[2]+'.oracle.json',JSON.stringify({results},null,2));
console.log(`TS core commands oracle: ${results.length} input/result/error/projection cases; original queue policy compared.`);

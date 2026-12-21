import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
const require=createRequire(resolve(process.cwd(),'package.json'));
const Schema=await import(require.resolve('effect/Schema'));
const RpcSchema=await import(require.resolve('effect/rpc/RpcSchema'));
const C=await import(pathToFileURL(resolve('../../packages/contracts/src/index.ts')));
const fixtures=JSON.parse(readFileSync(process.argv[2],'utf8'));
let chunks=0;
for(const fixture of fixtures){
 const rpc=C.WsRpcGroup.requests.get(fixture.method);
 assert.ok(rpc,`${fixture.method}: missing current TypeScript RPC`);
 const decode=(schema,value)=>{
  const decoded=Schema.decodeUnknownSync(Schema.toCodecJson(schema))(value);
  if(value?.instanceId&&value?.phase&&Object.hasOwn(value,'flowId')){
   if(value.interaction)assert.deepEqual(decoded.interaction,value.interaction,'decoder dropped or changed the native auth interaction');
   if(value.methods)assert.equal(decoded.methods.length,value.methods.length,'decoder dropped an advertised auth method');
  }
  return decoded;
 };
 try{
  if(fixture.error)decode(rpc.errorSchema,fixture.error);
  else if(RpcSchema.isStreamSchema(rpc.successSchema)){
   assert.ok(fixture.initial?.length,`${fixture.method}: no observed stream state`);
   for(const value of fixture.initial){decode(rpc.successSchema.success,value);chunks++;}
  }else decode(rpc.successSchema,fixture.value??null);
  if(fixture.method==='orchestration.getThreadProjection'){
   const raw=fixture.value;
   const decoded=decode(C.OrchestrationV2ThreadProjection,raw);
   for(const key of ['runs','attempts','nodes','subagents','providerSessions','providerThreads','providerTurns','runtimeRequests','messages','plans','turnItems','checkpointScopes','checkpoints','contextHandoffs','contextTransfers','visibleTurnItems'])assert.equal(decoded[key].length,raw[key].length,`${key}: decoder dropped native data`);
   assert.deepEqual(decoded.messages.map(x=>[x.role,x.text]),raw.messages.map(x=>[x.role,x.text]));
   assert.equal(decoded.thread.historyOrigin,'native');
  }
 }catch(error){throw new Error(`${fixture.method}: ${error.message}`);}
}
console.log(`TS provider oracle decoded ${fixtures.length} actual results/errors and ${chunks} stream chunks.`);

import assert from 'node:assert/strict';
import {readFileSync,writeFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
const require=createRequire(resolve(process.cwd(),'package.json'));
const Schema=await import(require.resolve('effect/Schema'));
const RpcSchema=await import(require.resolve('effect/rpc/RpcSchema'));
const DateTime=await import(require.resolve('effect/DateTime'));
const C=await import(pathToFileURL(resolve('../../packages/contracts/src/index.ts')));
const terminal=await import(pathToFileURL(resolve('../../packages/shared/src/terminalOutput.ts')));
const command=await import(pathToFileURL(resolve('../../packages/shared/src/commandOutput.ts')));
const fixtures=JSON.parse(readFileSync(process.argv[2],'utf8'));
const result=[];
for(const fixture of fixtures){
 if(fixture.method==='commandItemOutput'){
  const item={...fixture.commandItem,startedAt:DateTime.makeUnsafe(fixture.commandItem.startedAt),updatedAt:DateTime.makeUnsafe(fixture.commandItem.updatedAt)};
  assert.equal(command.commandItemOutput(item),fixture.expectedText);result.push({method:fixture.method,status:'PASS',source:'shared/commandOutput.ts'});continue;
 }
 const rpc=C.WsRpcGroup.requests.get(fixture.method);assert.ok(rpc,fixture.method);
 const stream=RpcSchema.isStreamSchema(rpc.successSchema);
 const roundtrip=(schema,value)=>{
  const codec=Schema.toCodecJson(schema);const decoded=Schema.decodeUnknownSync(codec)(value);const encoded=Schema.encodeSync(codec)(decoded);
  assert.deepEqual(Schema.encodeSync(codec)(Schema.decodeUnknownSync(codec)(encoded)),encoded,'codec encode/decode was not stable');
  if(fixture.method==='orchestration.getThreadProjection'){
   for(const key of ['runs','attempts','nodes','subagents','providerSessions','providerThreads','providerTurns','runtimeRequests','messages','plans','turnItems','checkpointScopes','checkpoints','contextHandoffs','contextTransfers','visibleTurnItems'])assert.equal(encoded[key].length,value[key].length,`${key}: decoder dropped persisted data`);
   assert.deepEqual(encoded.messages.map(x=>[x.role,x.text,Date.parse(x.createdAt)]),value.messages.map(x=>[x.role,x.text,Date.parse(x.createdAt)]));
  }else assert.deepEqual(encoded,value,`${fixture.method}: fields changed in actual codec roundtrip`);
 };
 try{
  if(fixture.error)roundtrip(stream?rpc.successSchema.error:rpc.errorSchema,fixture.error);
  else if(stream){assert.ok(fixture.frames?.length);for(const frame of fixture.frames)roundtrip(rpc.successSchema.success,frame);}
  else roundtrip(rpc.successSchema,fixture.value??null);
  if(fixture.method==='orchestration.subscribeCommandOutput'&&fixture.expectedText!==undefined){
   let state=terminal.EMPTY_TERMINAL_OUTPUT;
   for(const frame of fixture.frames){if(frame.kind==='replace')state=terminal.EMPTY_TERMINAL_OUTPUT;state=terminal.appendTerminalOutput(state,frame.text);}
   assert.equal(state.text,terminal.normalizeTerminalOutput(fixture.expectedText).text,'real client terminal output differs');
  }
 }catch(error){throw new Error(`${fixture.method}: ${error.message}`);}
 result.push({method:fixture.method,status:'PASS',kind:fixture.error?'error':stream?'stream':'unary',frames:fixture.frames?.length??0});
}
writeFileSync(process.argv[2]+'.oracle.json',JSON.stringify({results:result},null,2));
console.log(`TS retained core oracle: ${result.length} cases decoded and encoded against current source schemas.`);

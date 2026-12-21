import assert from 'node:assert/strict';
import {readFileSync,writeFileSync} from 'node:fs';
import {createRequire} from 'node:module';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
const require=createRequire(resolve(process.cwd(),'package.json'));
const Schema=await import(require.resolve('effect/Schema'));
const C=await import(pathToFileURL(resolve('../../packages/contracts/src/index.ts')));
const results=[];
const stable=(schema,value)=>{const codec=Schema.toCodecJson(schema);const decoded=Schema.decodeUnknownSync(codec)(value);const encoded=Schema.encodeSync(codec)(decoded);assert.deepEqual(Schema.encodeSync(codec)(Schema.decodeUnknownSync(codec)(encoded)),encoded);return {decoded,encoded};};
for(const f of JSON.parse(readFileSync(process.argv[2],'utf8'))){
 if(f.projection){const {decoded:p,encoded}=stable(C.OrchestrationV2ThreadProjection,f.projection);for(const key of ['runs','attempts','nodes','subagents','providerSessions','providerThreads','providerTurns','runtimeRequests','messages','plans','turnItems','checkpointScopes','checkpoints','contextHandoffs','contextTransfers','visibleTurnItems'])assert.equal(p[key].length,f.projection[key].length,`${f.name}: ${key} row discarded`);assert.deepEqual(p.turnItems.map(x=>[x.id,x.type]),f.projection.turnItems.map(x=>[x.id,x.type]));assert.deepEqual(p.visibleTurnItems.map(x=>x.item.id),f.projection.visibleTurnItems.map(x=>x.item.id));if(f.fullMessage)assert.ok(encoded.turnItems.some(x=>x.failure?.message===f.fullMessage||x.message===f.fullMessage),`${f.name}: full error text lost`);}
 if(f.stream){const {encoded}=stable(C.OrchestrationV2ThreadStreamItem,f.stream);assert.equal(encoded.kind,f.stream.kind);if(f.stream.kind==='event'){assert.equal(encoded.event.id,f.stream.event.id);assert.equal(encoded.sequence,f.stream.sequence);assert.equal(encoded.event.type,f.stream.event.type);if(f.stream.event.type==='turn-item.updated'){assert.equal(encoded.event.payload.id,f.stream.event.payload.id);if(f.stream.event.payload.type==='error')assert.ok(encoded.event.payload.failure);}}}
 if(f.failure){const {encoded}=stable(C.OrchestrationV2ProviderFailure,f.failure);assert.ok(encoded.message.length<=4096);assert.ok(encoded.code===null||encoded.code.length<=128);if(f.expected)for(const [key,value]of Object.entries(f.expected))assert.deepEqual(encoded[key],value,`${f.name}: ${key}`);}
 results.push({name:f.name,result:'PASS',projection:!!f.projection,stream:!!f.stream,failure:!!f.failure});
}
writeFileSync(process.argv[2]+'.oracle.json',JSON.stringify({results},null,2));
console.log(`Original failure/projection/thread stream codecs: ${results.length} decode + encode + stable roundtrips passed.`);

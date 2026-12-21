import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
const require = createRequire(resolve(process.cwd(), 'package.json'));
const Schema = await import(require.resolve('effect/Schema'));
const C = await import(pathToFileURL(resolve('../../packages/contracts/src/index.ts')));
const fixtures = JSON.parse(readFileSync(process.argv[2], 'utf8'));
let valid = 0, rejected = 0, failures = 0, successes = 0;
for (const fixture of fixtures.inputs) {
  const rpc = C.WsRpcGroup.requests.get(fixture.method);
  assert.ok(rpc);
  let decoded;
  try { decoded = Schema.decodeUnknownSync(Schema.toCodecJson(rpc.payloadSchema))(fixture.input); }
  catch { assert.equal(fixture.valid, false, `${fixture.method}: Go accepted invalid input`); rejected++; continue; }
  assert.equal(fixture.valid, true, `${fixture.method}: Go rejected valid input`);
  assert.deepEqual(fixture.normalized, Schema.encodeSync(Schema.toCodecJson(rpc.payloadSchema))(decoded));
  valid++;
}
for (const fixture of fixtures.results) {
  const rpc = C.WsRpcGroup.requests.get(fixture.method);
  if (fixture.error) {
    Schema.decodeUnknownSync(Schema.toCodecJson(rpc.errorSchema))(fixture.error);
    const Constructor = fixture.method === 'secrets.answerRequest' ? C.SecretRequestError : C.AgentFeedbackRequestError;
    assert.deepEqual(fixture.error, Schema.encodeSync(Schema.toCodecJson(rpc.errorSchema))(new Constructor({reason:fixture.error.reason,...(fixture.error.provider === undefined ? {} : {provider:fixture.error.provider})})));
    failures++;
  } else {
    assert.equal(fixture.value, null);
    Schema.decodeUnknownSync(Schema.toCodecJson(rpc.successSchema))(fixture.value);
    successes++;
  }
}
console.log(`Retained answer TS oracle: ${valid} normalized inputs, ${rejected} rejected inputs, ${failures} canonical typed failures, ${successes} void successes.`);

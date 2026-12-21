import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
const require = createRequire(resolve(process.cwd(), 'package.json'));
const Schema = await import(require.resolve('effect/Schema'));
const RpcSchema = await import(require.resolve('effect/rpc/RpcSchema'));
const C = await import(pathToFileURL(resolve('../../packages/contracts/src/index.ts')));
const shared = await import(pathToFileURL(resolve('../../packages/shared/src/keybindings.ts')));
const fixtures = JSON.parse(readFileSync(process.argv[2], 'utf8'));
let chunks = 0;
for (const fixture of fixtures) {
  const rpc = C.WsRpcGroup.requests.get(fixture.method);
  assert.ok(rpc, `${fixture.method}: missing real RPC schema`);
  const stream = RpcSchema.isStreamSchema(rpc.successSchema);
  const decode = (schema, value) => Schema.decodeUnknownSync(Schema.toCodecJson(schema))(value);
  try {
    if (fixture.error) decode(stream ? Schema.Union([rpc.errorSchema, rpc.successSchema.error]) : rpc.errorSchema, fixture.error);
    else if (stream) {
      for (const value of fixture.initial) { decode(rpc.successSchema.success, value); chunks++; }
    } else decode(rpc.successSchema, fixture.value ?? null);
  } catch (error) { throw new Error(`${fixture.method}: ${error.message}`); }
  if (fixture.method === 'server.upsertKeybinding' && fixture.value) {
    const custom = shared.compileResolvedKeybindingRule({key:'ctrl+shift+x',command:'chat.new',when:'a && !b'});
    const candidate = fixture.value.keybindings.find(rule => rule.command === custom.command && rule.shortcut.ctrlKey && rule.shortcut.shiftKey && rule.shortcut.key === 'x');
    assert.deepEqual(candidate, custom);
  }
}
console.log(`TS system RPC oracle: ${new Set(fixtures.map(x => x.method)).size} methods, ${fixtures.length} fixtures, ${chunks} stream chunks decoded against current contracts.`);

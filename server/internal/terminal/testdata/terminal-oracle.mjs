import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { pathToFileURL } from 'node:url';
import { TerminalError, TerminalWriteInput } from '../../../../packages/contracts/src/terminal.ts';
import { ptyInput } from '../../../../packages/shared/src/PtyAdapter.ts';
const require = createRequire(new URL('../../../../packages/contracts/package.json', import.meta.url));
const Schema = await import(pathToFileURL(require.resolve('effect/Schema')).href);
const fixtures = JSON.parse(await readFile(process.argv[2], 'utf8'));
let errors = 0;
let inputs = 0;
try {
  const errorCodec = Schema.toCodecJson(TerminalError);
  for (const fixture of fixtures.errors) {
    const decoded = Schema.decodeUnknownSync(errorCodec)(fixture);
    const encoded = Schema.encodeSync(errorCodec)(decoded);
    if (encoded._tag !== fixture._tag) throw new Error('terminal error discriminator did not round-trip');
    errors++;
  }
  const inputCodec = Schema.toCodecJson(TerminalWriteInput);
  for (const fixture of fixtures.input) {
    const payload = { threadId: 'fixture-thread', terminalId: 'term-1', data: fixture.data, binary: fixture.binary };
    const decoded = Schema.decodeUnknownSync(inputCodec)(payload);
    Schema.encodeSync(inputCodec)(decoded);
    const original = ptyInput(decoded.data, decoded.binary);
    const hex = Buffer.isBuffer(original) ? original.toString('hex') : Buffer.from(original, 'utf8').toString('hex');
    if (hex !== fixture.hex) throw new Error('Go PTY bytes differ from original shared PtyAdapter.ptyInput');
    inputs++;
  }
} catch (error) {
  console.error(String(error.message).slice(0, 2500));
  process.exit(1);
}
console.log(`PASS original terminal Schema.toCodecJson decode/encode: ${errors} business errors; ${inputs} UTF-8/latin1 cases match original PtyAdapter.ptyInput.`);

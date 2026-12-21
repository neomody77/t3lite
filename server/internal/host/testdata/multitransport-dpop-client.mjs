// Offline fixture: the application's real shared DPoP producer with a platform
// P-256 adapter. Only generated test keys are held here; nothing is persisted.
import readline from 'node:readline';
import {pathToFileURL} from 'node:url';
import path from 'node:path';
import {Effect, Layer, load, repo, Contracts, decodeJson} from '../../../compat/runtime.mjs';
const [Digest, SecureRandom, Signature, Rpc] = await Promise.all([
  'effect/crypto/Digest', 'effect/crypto/SecureRandom', 'effect/crypto/Signature', 'effect/rpc/Rpc',
].map(load));
const DpopProof = await import(pathToFileURL(path.join(repo, 'packages/client-runtime/src/relay/dpopProof.ts')).href);
const Shared = await import(pathToFileURL(path.join(repo, 'packages/shared/src/dpop.ts')).href);
const layer = Layer.mergeAll(Digest.layerWebCrypto, Signature.layerWebCrypto).pipe(Layer.provideMerge(SecureRandom.layerWebCrypto));
const run = effect => Effect.runPromise(effect.pipe(Effect.provide(layer)));
const keys = new Map();
async function keyFor(id) {
  if (!keys.has(id)) {
    keys.set(id, await run(Effect.gen(function* () {
      const service = yield* Signature.Signature;
      const pair = yield* Effect.promise(() => crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},false,['sign','verify']));
      const publicJwk = yield* Effect.promise(() => crypto.subtle.exportKey('jwk', pair.publicKey));
      const privateKey = yield* Signature.privateKeyFromCryptoKey(Signature.ecdsaP256,pair.privateKey).pipe(Effect.orDie);
      const key = {publicJwk, sign: bytes => service.sign(privateKey,bytes).pipe(Effect.orDie)};
      return {key,thumbprint:yield* DpopProof.thumbprint(publicJwk)};
    })));
  }
  return keys.get(id);
}
for await (const line of readline.createInterface({input:process.stdin,crlfDelay:Infinity})) {
  try {
    const input=JSON.parse(line);
    if(input.op==='validate-exit') {
      const rpc=Contracts.WsRpcGroup.requests.get(input.method);
      if(!rpc)throw Error('missing original RPC declaration');
      decodeJson(Rpc.exitSchema(rpc),input.exit);
      process.stdout.write(JSON.stringify({ok:true})+'\n');
      continue;
    }
    const loaded=await keyFor(input.key??'existing');
    const proof=await run(DpopProof.createProof({method:input.method,url:input.url,...(input.token?{accessToken:input.token}:{}),key:loaded.key}));
    const verified=Shared.verifyDpopProof({proof,method:input.method,url:input.url,...(input.token?{expectedAccessToken:input.token}:{}),expectedThumbprint:loaded.thumbprint,nowEpochSeconds:Math.floor(Date.now()/1000)});
    if(!verified.ok)throw Error('original proof verification rejected generated test proof');
    process.stdout.write(JSON.stringify({proof,thumbprint:loaded.thumbprint,verified:true})+'\n');
  } catch {
    // Never echo request inputs, tokens, proofs, keys or exception context.
    process.stdout.write(JSON.stringify({error:'offline client proof fixture failed'})+'\n');
    process.exitCode=1;
  }
}

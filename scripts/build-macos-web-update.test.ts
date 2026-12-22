import { assert, it } from "@effect/vitest";
import * as NodeCrypto from "@effect/platform-node/NodeCrypto";
import * as NodeServices from "@effect/platform-node/NodeServices";
import * as Effect from "effect/Effect";
import * as FileSystem from "effect/FileSystem";
import * as Path from "effect/Path";
import * as NodeZlib from "node:zlib";

import {
  MACOS_NATIVE_BRIDGE_VERSION,
  buildMacosWebUpdate,
  computeWebBundleInventory,
  isIncludedMacosWebPath,
  macosWebUpdateCaddyfile,
  writeMacosWebMeta,
  type BuildMacosWebUpdateInput,
} from "./build-macos-web-update.ts";

const fixture = Effect.fn("macosWebUpdateTest.fixture")(function* () {
  const fs = yield* FileSystem.FileSystem;
  const path = yield* Path.Path;
  const root = yield* fs.makeTempDirectoryScoped({ prefix: "t3lite-macos-ota-test-" });
  const webDir = path.join(root, "web");
  for (const dir of [
    "assets",
    "assets/pdfjs-5.0.0",
    ".vite",
    ".well-known",
    "rtc",
  ]) {
    yield* fs.makeDirectory(path.join(webDir, dir), { recursive: true });
  }
  yield* fs.writeFileString(path.join(webDir, "index.html"), "<!doctype html><html>hello</html>");
  yield* fs.writeFileString(path.join(webDir, "assets/app-abc123.js"), "console.log('ok');");
  yield* fs.writeFileString(path.join(webDir, "assets/pdfjs-5.0.0/decoder.wasm"), "wasm-bytes");
  // Duplicate content should share a single content-addressed asset file.
  yield* fs.writeFileString(path.join(webDir, "assets/copy.js"), "console.log('ok');");

  // These must never be included in inventory or published assets.
  yield* fs.writeFileString(path.join(webDir, ".DS_Store"), "ds");
  yield* fs.writeFileString(path.join(webDir, ".env.local"), "SECRET=nope");
  yield* fs.writeFileString(path.join(webDir, ".vite/manifest.json"), "{}");
  yield* fs.writeFileString(path.join(webDir, ".well-known/assetlinks.json"), "[]");
  yield* fs.writeFileString(path.join(webDir, "rtc/tailcat.wasm"), "rtc");
  yield* fs.writeFileString(path.join(webDir, "assets/app-abc123.js.map"), "sourcemap");
  yield* fs.writeFileString(path.join(webDir, "assets/tailcat-123.wasm"), "tailcat");
  yield* fs.writeFileString(path.join(webDir, "private.key"), "PRIVATE KEY");
  yield* fs.writeFileString(path.join(webDir, "cert.pem"), "CERT");

  const input: BuildMacosWebUpdateInput = {
    webDir,
    outputDir: path.join(root, "publish"),
    updateUrl: "https://updates.example.test/updates/macos/manifest.json",
    allowLocalHttp: false,
    version: "0.1.0",
    commit: "abc1234",
    createdAt: "2026-12-22T12:00:00.000Z",
    minBridgeVersion: MACOS_NATIVE_BRIDGE_VERSION,
  };
  return { fs, path, root, webDir, input };
});

const withPlatform = Effect.provide([NodeServices.layer, NodeCrypto.layer]);

it.effect("filters excluded paths cleanly", () =>
  Effect.sync(() => {
    assert.equal(isIncludedMacosWebPath("index.html"), true);
    assert.equal(isIncludedMacosWebPath("assets/app-123.js"), true);
    assert.equal(isIncludedMacosWebPath("assets/pdfjs-5.0.0/decoder.wasm"), true);
    assert.equal(isIncludedMacosWebPath(".vite/manifest.json"), false);
    assert.equal(isIncludedMacosWebPath(".well-known/assetlinks.json"), false);
    assert.equal(isIncludedMacosWebPath(".DS_Store"), false);
    assert.equal(isIncludedMacosWebPath("rtc/tailcat.wasm"), false);
    assert.equal(isIncludedMacosWebPath("assets/app.js.map"), false);
    assert.equal(isIncludedMacosWebPath("assets/tailcat.wasm"), false);
    assert.equal(isIncludedMacosWebPath("private.key"), false);
    assert.equal(isIncludedMacosWebPath("cert.pem"), false);
    assert.equal(isIncludedMacosWebPath("../escape.js"), false);
    assert.equal(isIncludedMacosWebPath("/abs.js"), false);
  }),
);

it.effect(
  "publishes deterministic manifest, deduplicated precompressed assets, matching meta and caddy fragment",
  () =>
    Effect.gen(function* () {
      const { fs, path, root, webDir, input } = yield* fixture();
      const first = yield* buildMacosWebUpdate(input);
      const manifestRaw = yield* fs.readFileString(first.manifestPath);
      const second = yield* buildMacosWebUpdate(input);
      assert.deepEqual(second, first);
      assert.equal(yield* fs.readFileString(first.manifestPath), manifestRaw);

      const manifest = JSON.parse(manifestRaw);
      assert.equal(manifest.schemaVersion, 1);
      assert.match(
        manifest.id,
        /^[a-f0-9]{8}-[a-f0-9]{4}-8[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/,
      );
      assert.equal(manifest.version, "0.1.0");
      assert.equal(manifest.commit, "abc1234");
      assert.equal(manifest.createdAt, input.createdAt);
      assert.equal(manifest.minBridgeVersion, 1);
      assert.equal(manifest.assetBaseUrl, "https://updates.example.test/updates/assets");
      assert.deepEqual(
        manifest.files.map((f: { path: string }) => f.path),
        [
          "assets/app-abc123.js",
          "assets/copy.js",
          "assets/pdfjs-5.0.0/decoder.wasm",
          "index.html",
        ],
      );
      // 4 logical files, 3 unique hashes -> 3 * (raw + gz + br) = 9 files in assets/.
      assert.equal(first.assetCount, 3);
      assert.equal((yield* fs.readDirectory(path.join(input.outputDir, "assets"))).length, 9);

      for (const file of manifest.files) {
        const assetPath = path.join(input.outputDir, "assets", file.sha256);
        const raw = yield* fs.readFile(assetPath);
        assert.equal(raw.byteLength, file.size);
        assert.deepEqual(
          new Uint8Array(NodeZlib.gunzipSync(yield* fs.readFile(`${assetPath}.gz`))),
          raw,
        );
        assert.deepEqual(
          new Uint8Array(NodeZlib.brotliDecompressSync(yield* fs.readFile(`${assetPath}.br`))),
          raw,
        );
      }

      assert.equal(
        new TextDecoder().decode(
          NodeZlib.gunzipSync(yield* fs.readFile(`${first.manifestPath}.gz`)),
        ),
        manifestRaw,
      );
      assert.equal(
        new TextDecoder().decode(
          NodeZlib.brotliDecompressSync(yield* fs.readFile(`${first.manifestPath}.br`)),
        ),
        manifestRaw,
      );

      const meta = yield* writeMacosWebMeta({
        webDir,
        metaPath: path.join(root, "web-meta.json"),
        version: "0.1.0",
        commit: "abc1234",
        createdAt: input.createdAt,
        bridgeVersion: 1,
      });
      assert.equal(meta.bundleHash, manifest.bundleHash);
      assert.equal(meta.indexSha256, manifest.indexSha256);
      const metaJson = JSON.parse(yield* fs.readFileString(meta.metaPath));
      assert.equal(metaJson.bundleHash, manifest.bundleHash);
      assert.equal(metaJson.indexSha256, manifest.indexSha256);
      assert.equal(metaJson.bridgeVersion, 1);

      const caddy = yield* fs.readFileString(path.join(input.outputDir, "Caddyfile.macos.fragment"));
      assert.equal(caddy, macosWebUpdateCaddyfile(input.updateUrl));
      assert.include(caddy, "path /macos/manifest.json");
      assert.include(caddy, "precompressed br gzip");
      assert.include(caddy, 'respond "" 204');
    }).pipe(Effect.scoped, withPlatform),
);

it.effect(
  "rejects unsafe URLs, symlink escapes, missing index.html, case collisions and nested output dirs",
  () =>
    Effect.gen(function* () {
      const { fs, path, root, webDir, input } = yield* fixture();
      for (const override of [
        { updateUrl: "http://updates.example.test/updates/macos/manifest.json", allowLocalHttp: true },
        { updateUrl: "https://t3.codes/updates/macos/manifest.json" },
        { updateUrl: "https://updates.example.test/updates/manifest" },
        { updateUrl: "https://updates.example.test/updates/macos/manifest.json?foo=bar" },
        { updateUrl: "https://user:pass@updates.example.test/updates/macos/manifest.json" },
        { createdAt: "now" },
        { version: "" },
        { minBridgeVersion: 0 },
        { outputDir: path.join(webDir, "out") },
      ]) {
        assert.equal(
          (yield* Effect.exit(buildMacosWebUpdate({ ...input, ...override })))._tag,
          "Failure",
        );
      }

      // Symlink escape must fail.
      const secretPath = path.join(root, "secret.txt");
      yield* fs.writeFileString(secretPath, "nope");
      const linkDir = path.join(root, "web-symlink");
      yield* fs.makeDirectory(linkDir, { recursive: true });
      yield* fs.writeFileString(path.join(linkDir, "index.html"), "<!doctype html>");
      yield* fs.symlink(secretPath, path.join(linkDir, "leak.js"));
      assert.equal((yield* Effect.exit(computeWebBundleInventory(linkDir)))._tag, "Failure");

      // Missing index.html must fail.
      const noIndexDir = path.join(root, "web-no-index");
      yield* fs.makeDirectory(noIndexDir, { recursive: true });
      yield* fs.writeFileString(path.join(noIndexDir, "app.js"), "1");
      assert.equal((yield* Effect.exit(computeWebBundleInventory(noIndexDir)))._tag, "Failure");

      // Case-insensitive collision must fail (skip only if OS rejects creating both names).
      const collisionDir = path.join(root, "web-collision");
      yield* fs.makeDirectory(collisionDir, { recursive: true });
      yield* fs.writeFileString(path.join(collisionDir, "index.html"), "<!doctype html>");
      const createdBoth = yield* Effect.gen(function* () {
        yield* fs.writeFileString(path.join(collisionDir, "App.js"), "1");
        yield* fs.writeFileString(path.join(collisionDir, "app.js"), "2");
        const entries = yield* fs.readDirectory(collisionDir);
        return entries.includes("App.js") && entries.includes("app.js");
      }).pipe(Effect.orElseSucceed(() => false));
      if (createdBoth) {
        assert.equal(
          (yield* Effect.exit(computeWebBundleInventory(collisionDir)))._tag,
          "Failure",
        );
      }
    }).pipe(Effect.scoped, withPlatform),
);

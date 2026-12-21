import { assert, it } from "@effect/vitest";
import * as NodeCrypto from "@effect/platform-node/NodeCrypto";
import * as NodeServices from "@effect/platform-node/NodeServices";
import * as Effect from "effect/Effect";
import * as FileSystem from "effect/FileSystem";
import * as Path from "effect/Path";
import * as NodeZlib from "node:zlib";

import { buildMobileUpdate, type BuildMobileUpdateInput } from "./build-mobile-update.ts";
import { MOBILE_APP_IDENTITIES } from "./lib/mobile-app-identity.ts";

const assetKey = "0123456789abcdef0123456789abcdef";
const fixture = Effect.fn("mobileUpdateTest.fixture")(function* () {
  const fs = yield* FileSystem.FileSystem;
  const path = yield* Path.Path;
  const root = yield* fs.makeTempDirectoryScoped({ prefix: "t3lite-update-test-" });
  const exportDir = path.join(root, "export");
  for (const dir of ["assets", "_expo/static/js/android", "_expo/static/js/ios"]) {
    yield* fs.makeDirectory(path.join(exportDir, dir), { recursive: true });
  }
  yield* fs.writeFileString(
    path.join(exportDir, "_expo/static/js/android/main.hbc"),
    "android-bundle",
  );
  yield* fs.writeFileString(path.join(exportDir, "_expo/static/js/ios/main.hbc"), "ios-bundle");
  yield* fs.writeFileString(path.join(exportDir, "assets", assetKey), "public-image");
  // These must never be copied into the publication tree.
  yield* fs.writeFileString(path.join(exportDir, "private.key"), "PRIVATE KEY");
  yield* fs.writeFileString(
    path.join(exportDir, "_expo/static/js/android/main.hbc.map"),
    "private-source-map",
  );
  const metadata = {
    version: 0,
    bundler: "metro",
    fileMetadata: {
      android: {
        bundle: "_expo/static/js/android/main.hbc",
        assets: [{ path: `assets/${assetKey}`, ext: "png" }],
      },
      ios: {
        bundle: "_expo/static/js/ios/main.hbc",
        assets: [{ path: `assets/${assetKey}`, ext: "png" }],
      },
    },
  };
  const metadataPath = path.join(exportDir, "metadata.json");
  yield* fs.writeFileString(metadataPath, JSON.stringify(metadata));
  const input: BuildMobileUpdateInput = {
    exportDir,
    outputDir: path.join(root, "publish"),
    updateUrl: "https://updates.example.test/updates/manifest",
    allowLocalHttp: false,
    runtimeVersion: "a".repeat(40),
    platform: "android",
    appVariant: "preview",
    createdAt: "2026-12-13T00:00:00.000Z",
  };
  return { fs, path, root, metadata, metadataPath, input };
});

const withPlatform = Effect.provide([NodeServices.layer, NodeCrypto.layer]);

it.effect(
  "publishes deterministic protocol manifests, RN keys, integrity hashes and precompressed public assets",
  () =>
    Effect.gen(function* () {
      const { fs, path, input } = yield* fixture();
      const first = yield* buildMobileUpdate(input);
      const before = yield* fs.readFileString(first.manifestPath);
      assert.deepEqual(yield* buildMobileUpdate(input), first);
      assert.equal(yield* fs.readFileString(first.manifestPath), before);
      const manifest = JSON.parse(before);
      assert.match(
        manifest.id,
        /^[a-f0-9]{8}-[a-f0-9]{4}-8[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/,
      );
      assert.equal(manifest.createdAt, input.createdAt);
      assert.equal(manifest.runtimeVersion, input.runtimeVersion);
      assert.equal(manifest.extra.expoClient.extra.appVariant, "preview");
      assert.equal(manifest.extra.expoClient.updates.url, input.updateUrl);
      assert.equal(manifest.assets[0].key, assetKey);
      for (const asset of [manifest.launchAsset, ...manifest.assets]) {
        const url = new URL(asset.url);
        assert.match(url.pathname, /^\/updates\/assets\/[a-f0-9]{64}$/);
        const hex = url.pathname.split("/").at(-1)!;
        assert.equal(Buffer.from(asset.hash, "base64url").toString("hex"), hex);
        const file = path.join(input.outputDir, "assets", hex);
        const bytes = yield* fs.readFile(file);
        assert.deepEqual(
          new Uint8Array(NodeZlib.gunzipSync(yield* fs.readFile(`${file}.gz`))),
          bytes,
        );
        assert.deepEqual(
          new Uint8Array(NodeZlib.brotliDecompressSync(yield* fs.readFile(`${file}.br`))),
          bytes,
        );
      }
      assert.equal(
        new TextDecoder().decode(
          NodeZlib.gunzipSync(yield* fs.readFile(`${first.manifestPath}.gz`)),
        ),
        before,
      );
      assert.equal(yield* fs.exists(path.join(input.outputDir, "private.key")), false);
      assert.equal(yield* fs.exists(path.join(input.outputDir, "metadata.json")), false);
      assert.equal((yield* fs.readDirectory(path.join(input.outputDir, "assets"))).length, 6);
      const ios = yield* buildMobileUpdate({ ...input, platform: "ios" });
      assert.notEqual(ios.id, first.id);
      assert.include(ios.manifestPath, "/ios/manifest.json");
      const caddy = yield* fs.readFileString(path.join(input.outputDir, "Caddyfile.fragment"));
      assert.include(caddy, "path /manifest");
      assert.include(caddy, "header Expo-Protocol-Version 1");
      assert.include(caddy, 'respond "" 204');
      assert.include(caddy, "precompressed br gzip");
      assert.include(caddy, 'header Cache-Control "public, max-age=31536000, immutable"');
      assert.isBelow(caddy.indexOf("handle @assets"), caddy.indexOf("handle @feed"));
    }).pipe(Effect.scoped, withPlatform),
);

it.effect("retains each standalone variant's deep-link scheme in the launched public config", () =>
  Effect.gen(function* () {
    const { fs, input } = yield* fixture();
    for (const [appVariant, scheme] of [
      ["production", "t3lite"],
      ["preview", "t3lite-preview"],
      ["development", "t3lite-dev"],
    ] as const) {
      const update = yield* buildMobileUpdate({ ...input, appVariant });
      const manifest = JSON.parse(yield* fs.readFileString(update.manifestPath));
      const config = manifest.extra.expoClient;
      const identity = MOBILE_APP_IDENTITIES[appVariant];
      assert.equal(config.scheme, scheme);
      assert.equal(config.name, identity.appName);
      assert.equal(config.scheme, identity.scheme);
      assert.deepEqual(config.android, { package: identity.androidPackage });
      assert.deepEqual(config.ios, { bundleIdentifier: identity.iosBundleIdentifier });
      assert.equal(config.slug, "t3lite");
      assert.deepEqual(config.platforms, [input.platform]);
      assert.deepEqual(config.updates, { enabled: true, url: input.updateUrl });
      assert.deepEqual(config.extra, { appVariant });
    }
  }).pipe(Effect.scoped, withPlatform),
);

it.effect(
  "rejects unsafe metadata, symlink escapes, unsupported runtimes and public HTTP feeds",
  () =>
    Effect.gen(function* () {
      const { fs, path, root, metadata, metadataPath, input } = yield* fixture();
      for (const override of [
        { runtimeVersion: "2.3.0" },
        { updateUrl: "http://public.example.test/updates/manifest", allowLocalHttp: true },
        { updateUrl: "https://u.expo.dev/project/manifest" },
        { updateUrl: "https://updates.example.test/updates/manifest?token=example" },
        { createdAt: "now" },
      ]) {
        assert.equal(
          (yield* Effect.exit(buildMobileUpdate({ ...input, ...override })))._tag,
          "Failure",
        );
      }
      const asset = metadata.fileMetadata.android.assets[0]!;
      for (const unsafe of [
        "../private.key",
        "/etc/passwd",
        `assets/../../private.key`,
        `assets/${assetKey}.map`,
      ]) {
        asset.path = unsafe;
        yield* fs.writeFileString(metadataPath, JSON.stringify(metadata));
        assert.equal((yield* Effect.exit(buildMobileUpdate(input)))._tag, "Failure");
      }
      asset.path = `assets/${assetKey}`;
      yield* fs.writeFileString(metadataPath, JSON.stringify(metadata));
      yield* fs.remove(path.join(input.exportDir, asset.path));
      const privateFile = path.join(root, "private.key");
      yield* fs.writeFileString(privateFile, "PRIVATE KEY");
      yield* fs.symlink(privateFile, path.join(input.exportDir, asset.path));
      assert.equal((yield* Effect.exit(buildMobileUpdate(input)))._tag, "Failure");
      assert.equal(
        (yield* Effect.exit(
          buildMobileUpdate({ ...input, platform: "ios", outputDir: input.exportDir }),
        ))._tag,
        "Failure",
      );
    }).pipe(Effect.scoped, withPlatform),
);

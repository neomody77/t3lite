#!/usr/bin/env node
// zlib precompresses public export bytes locally; no compression runs on the gateway.
import * as NodeZlib from "node:zlib";
import * as NodeCrypto from "@effect/platform-node/NodeCrypto";
import * as NodeRuntime from "@effect/platform-node/NodeRuntime";
import * as NodeServices from "@effect/platform-node/NodeServices";
import * as Effect from "effect/Effect";
import * as FileSystem from "effect/FileSystem";
import * as Path from "effect/Path";
import * as Schema from "effect/Schema";
import * as Digest from "effect/crypto/Digest";
import * as Base64Url from "effect/encoding/Base64Url";
import * as Hex from "effect/encoding/Hex";
import { Command, Flag } from "effect/cli";

import { MOBILE_APP_IDENTITIES } from "./lib/mobile-app-identity.ts";
import { resolveT3liteUpdateUrl } from "./lib/mobile-update-source.ts";

const encodeJson = Schema.encodeEffect(Schema.fromJsonString(Schema.Unknown));

export class MobileUpdateError extends Schema.TaggedError<MobileUpdateError>()(
  "MobileUpdateError",
  {
    message: Schema.String,
  },
) {}

const PlatformMetadata = Schema.Struct({
  bundle: Schema.String,
  assets: Schema.Array(Schema.Struct({ path: Schema.String, ext: Schema.String })),
});
const ExportMetadata = Schema.Struct({
  version: Schema.Literal(0),
  bundler: Schema.Literal("metro"),
  fileMetadata: Schema.Struct({
    android: Schema.optional(PlatformMetadata),
    ios: Schema.optional(PlatformMetadata),
  }),
});

export interface BuildMobileUpdateInput {
  readonly exportDir: string;
  readonly outputDir: string;
  readonly updateUrl: string;
  readonly allowLocalHttp: boolean;
  readonly runtimeVersion: string;
  readonly platform: "android" | "ios";
  readonly createdAt: string;
  readonly appVariant: "development" | "preview" | "production";
}

const assertInput = Effect.fn("mobileUpdate.assertInput")(function* (
  input: BuildMobileUpdateInput,
) {
  if (!/^[a-f0-9]{40}$/.test(input.runtimeVersion)) {
    return yield* new MobileUpdateError({
      message:
        "runtime-version must be the SDK's resolved native fingerprint (40 lowercase hex digits).",
    });
  }
  if (
    !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(input.createdAt) ||
    !Number.isFinite(Date.parse(input.createdAt))
  ) {
    return yield* new MobileUpdateError({
      message: "created-at must be a fixed UTC ISO timestamp, e.g. 2026-12-13T12:00:00.000Z.",
    });
  }
  return yield* Effect.try({
    try: () => {
      const url = resolveT3liteUpdateUrl(input.updateUrl, input.allowLocalHttp);
      if (!url) throw new Error("An explicit update-url is required.");
      const parsed = new URL(url);
      if (!/^\/[A-Za-z0-9/_-]+\/manifest$/.test(parsed.pathname)) {
        throw new Error(
          "update-url must use a dedicated /prefix/manifest path, e.g. /t3lite-updates/manifest.",
        );
      }
      return url;
    },
    catch: (cause) =>
      new MobileUpdateError({
        message: cause instanceof Error ? cause.message : "Invalid update URL.",
      }),
  });
});

const readPublicExportFile = Effect.fn("mobileUpdate.readPublicExportFile")(function* (
  root: string,
  relative: string,
) {
  const fs = yield* FileSystem.FileSystem;
  const path = yield* Path.Path;
  if (
    !/^[A-Za-z0-9_./-]+$/.test(relative) ||
    relative.split("/").some((part) => part === ".." || part === "." || !part)
  ) {
    return yield* new MobileUpdateError({
      message: "Export metadata contains an unsafe resource path.",
    });
  }
  const file = yield* fs.realPath(path.resolve(root, relative));
  const within = path.relative(root, file);
  if (
    path.isAbsolute(relative) ||
    path.isAbsolute(within) ||
    within.startsWith("..") ||
    (yield* fs.stat(file)).type !== "File"
  ) {
    return yield* new MobileUpdateError({
      message: "Export resources must be regular files inside the export directory.",
    });
  }
  return yield* fs.readFile(file);
});

const hashBytes = Effect.fn("mobileUpdate.hashBytes")(function* (bytes: Uint8Array) {
  return yield* (yield* Digest.Digest).digest(Digest.sha256, bytes);
});

const writeCompressed = Effect.fn("mobileUpdate.writeCompressed")(function* (
  file: string,
  bytes: Uint8Array,
) {
  const fs = yield* FileSystem.FileSystem;
  yield* fs.writeFile(file, bytes);
  const compressed = yield* Effect.try({
    try: () => ({ gzip: NodeZlib.gzipSync(bytes), brotli: NodeZlib.brotliCompressSync(bytes) }),
    catch: () =>
      new MobileUpdateError({ message: "Could not precompress public update resources." }),
  });
  yield* fs.writeFile(`${file}.gz`, compressed.gzip);
  yield* fs.writeFile(`${file}.br`, compressed.brotli);
});

const contentType = (ext: string) => {
  const types: Readonly<Record<string, string>> = {
    png: "image/png",
    jpg: "image/jpeg",
    jpeg: "image/jpeg",
    webp: "image/webp",
    gif: "image/gif",
    avif: "image/avif",
    svg: "image/svg+xml",
    ttf: "font/ttf",
    otf: "font/otf",
    mp4: "video/mp4",
    mp3: "audio/mpeg",
    wav: "audio/wav",
    json: "application/json",
  };
  return types[ext] ?? "application/octet-stream";
};

/** A fragment for the existing Caddy site; no process, scanning, or compression on the gateway. */
export function mobileUpdateCaddyfile(updateUrl: string) {
  const prefix = new URL(updateUrl).pathname.replace(/\/manifest$/, "");
  return `# Put before generic GET/HEAD handlers and reverse_proxy in the existing site.
handle_path ${prefix}/* {
  root * /data/t3lite/updates
  route {
    @assets path_regexp t3lite_assets ^/assets/[a-f0-9]{64}$
    handle @assets {
      header Cache-Control "public, max-age=31536000, immutable"
      file_server {
        precompressed br gzip
      }
    }
    @feed {
      path /manifest
      header_regexp t3lite_platform Expo-Platform ^(android|ios)$
      header_regexp t3lite_runtime Expo-Runtime-Version ^[a-f0-9]{40}$
    }
    handle @feed {
      rewrite * /{header.Expo-Runtime-Version}/{header.Expo-Platform}/manifest.json
      header Expo-Protocol-Version 1
      header Expo-Sfv-Version 0
      header Cache-Control "no-cache"
      header Vary "Expo-Platform, Expo-Runtime-Version, Accept-Encoding"
      @published file {path}
      handle @published {
        header Content-Type application/json
        file_server {
          precompressed br gzip
        }
      }
      respond "" 204
    }
    respond "" 404
  }
}
`;
}

export const buildMobileUpdate = Effect.fn("buildMobileUpdate")(function* (
  input: BuildMobileUpdateInput,
) {
  const updateUrl = yield* assertInput(input);
  const assetBaseUrl = updateUrl.replace(/\/manifest$/, "");
  const fs = yield* FileSystem.FileSystem;
  const path = yield* Path.Path;
  const exportRoot = yield* fs.realPath(input.exportDir);
  yield* fs.makeDirectory(input.outputDir, { recursive: true });
  const outputRoot = yield* fs.realPath(input.outputDir);
  const outputRelative = path.relative(exportRoot, outputRoot);
  if (
    outputRelative === "" ||
    (!path.isAbsolute(outputRelative) && !outputRelative.startsWith(".."))
  ) {
    return yield* new MobileUpdateError({
      message: "Keep the publication directory outside the Expo export directory.",
    });
  }
  const metadata = yield* fs.readFileString(path.join(exportRoot, "metadata.json")).pipe(
    Effect.flatMap(Schema.decodeUnknownEffect(Schema.fromJsonString(ExportMetadata))),
    Effect.mapError(
      () =>
        new MobileUpdateError({
          message: "Expected Expo SDK 58 metro metadata.json from expo export.",
        }),
    ),
  );
  const platformMetadata = metadata.fileMetadata[input.platform];
  if (
    !platformMetadata ||
    !new RegExp(`^_expo/static/js/${input.platform}/[A-Za-z0-9_-]+\\.(hbc|js)$`).test(
      platformMetadata.bundle,
    )
  ) {
    return yield* new MobileUpdateError({
      message: "The export must contain the selected platform's Hermes or JS launch bundle.",
    });
  }
  const assetsDir = path.join(outputRoot, "assets");
  yield* fs.makeDirectory(assetsDir, { recursive: true });

  const publishAsset = Effect.fn("mobileUpdate.publishAsset")(function* (
    relative: string,
    key: string,
    ext: string,
    mime: string,
  ) {
    const bytes = yield* readPublicExportFile(exportRoot, relative);
    const hash = yield* hashBytes(bytes);
    const name = Hex.encode(hash);
    yield* writeCompressed(path.join(assetsDir, name), bytes);
    return {
      key,
      hash: Base64Url.encode(hash),
      fileExtension: `.${ext}`,
      contentType: mime,
      url: `${assetBaseUrl}/assets/${name}`,
    };
  });
  const bundleBytes = yield* readPublicExportFile(exportRoot, platformMetadata.bundle);
  const bundleKey = Hex.encode(yield* hashBytes(bundleBytes));
  const launchAsset = yield* publishAsset(
    platformMetadata.bundle,
    bundleKey,
    path.extname(platformMetadata.bundle).slice(1),
    "application/javascript",
  );
  const assets = yield* Effect.forEach(platformMetadata.assets, (asset) => {
    if (
      !/^assets\/[a-f0-9]{32}$/.test(asset.path) ||
      !/^[a-zA-Z0-9]+$/.test(asset.ext) ||
      /^(map|pem|key)$/i.test(asset.ext)
    ) {
      return Effect.fail(
        new MobileUpdateError({
          message:
            "Only standard Expo hashed public assets are supported; source maps and keys cannot be published.",
        }),
      );
    }
    // React Native resolves local resources by Expo's original file hash, not the SHA256 URL.
    return publishAsset(asset.path, path.basename(asset.path), asset.ext, contentType(asset.ext));
  });
  const payload = {
    createdAt: input.createdAt,
    runtimeVersion: input.runtimeVersion,
    launchAsset,
    assets,
    metadata: { platform: input.platform },
    extra: {
      expoClient: {
        name: MOBILE_APP_IDENTITIES[input.appVariant].appName,
        slug: "t3lite",
        // Expo Linking resolves standalone deep links from the launched update's public config.
        scheme: MOBILE_APP_IDENTITIES[input.appVariant].scheme,
        android: { package: MOBILE_APP_IDENTITIES[input.appVariant].androidPackage },
        ios: { bundleIdentifier: MOBILE_APP_IDENTITIES[input.appVariant].iosBundleIdentifier },
        platforms: [input.platform],
        updates: { enabled: true, url: updateUrl },
        extra: { appVariant: input.appVariant },
      },
    },
  };
  const identity = Hex.encode(
    yield* hashBytes(new TextEncoder().encode(yield* encodeJson(payload))),
  );
  // Deterministic UUID v8: all check/fetch requests for a release share its ID and timestamp.
  const id = `${identity.slice(0, 8)}-${identity.slice(8, 12)}-8${identity.slice(13, 16)}-${((parseInt(identity[16]!, 16) & 3) | 8).toString(16)}${identity.slice(17, 20)}-${identity.slice(20, 32)}`;
  const manifest = { id, ...payload };
  const manifestDir = path.join(outputRoot, input.runtimeVersion, input.platform);
  yield* fs.makeDirectory(manifestDir, { recursive: true });
  yield* writeCompressed(
    path.join(manifestDir, "manifest.json"),
    new TextEncoder().encode(yield* encodeJson(manifest)),
  );
  yield* fs.writeFileString(
    path.join(outputRoot, "Caddyfile.fragment"),
    mobileUpdateCaddyfile(updateUrl),
  );
  return {
    id,
    manifestPath: path.join(manifestDir, "manifest.json"),
    assetCount: assets.length + 1,
  };
});

const command = Command.make(
  "build-mobile-update",
  {
    exportDir: Flag.String("export-dir"),
    outputDir: Flag.String("output-dir"),
    updateUrl: Flag.String("update-url"),
    allowLocalHttp: Flag.Boolean("allow-local-http").pipe(Flag.withDefault(false)),
    runtimeVersion: Flag.String("runtime-version"),
    platform: Flag.Literals("platform", ["android", "ios"]),
    createdAt: Flag.String("created-at"),
    appVariant: Flag.Literals("app-variant", ["development", "preview", "production"]).pipe(
      Flag.withDefault("production"),
    ),
  },
  (input) => buildMobileUpdate(input).pipe(Effect.flatMap((result) => Effect.logInfo(result))),
);

if (import.meta.main) {
  Command.run(command, { version: "0.0.0" }).pipe(
    Effect.provide([NodeServices.layer, NodeCrypto.layer]),
    NodeRuntime.runMain,
  );
}

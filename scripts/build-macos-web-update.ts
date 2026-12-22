#!/usr/bin/env node
// Precompresses public macOS Web OTA bytes locally; no compression runs on the gateway.
import * as NodeZlib from "node:zlib";
import * as NodeCrypto from "@effect/platform-node/NodeCrypto";
import * as NodeRuntime from "@effect/platform-node/NodeRuntime";
import * as NodeServices from "@effect/platform-node/NodeServices";
import * as DateTime from "effect/DateTime";
import * as Effect from "effect/Effect";
import * as FileSystem from "effect/FileSystem";
import * as Path from "effect/Path";
import * as Schema from "effect/Schema";
import * as Digest from "effect/crypto/Digest";
import * as Hex from "effect/encoding/Hex";
import { Command, Flag } from "effect/cli";

import { resolveT3liteUpdateUrl } from "./lib/mobile-update-source.ts";

export const MACOS_NATIVE_BRIDGE_VERSION = 1;
export const MACOS_OTA_SCHEMA_VERSION = 1;

const encodeJson = Schema.encodeEffect(Schema.fromJsonString(Schema.Unknown));

const MANIFEST_PATH_PATTERN = /^\/[A-Za-z0-9/_-]+\/macos\/manifest\.json$/;
const SAFE_SEGMENT_PATTERN = /^[A-Za-z0-9._@+-]+$/;
const CREATED_AT_PATTERN = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/;
const EXCLUDED_EXT_PATTERN = /\.(?:map|pem|key)$/i;
const TAILCAT_WASM_PATTERN = /tailcat.*\.wasm$/i;
const POSITIVE_INT_PATTERN = /^[1-9][0-9]*$/;

export class MacosWebUpdateError extends Schema.TaggedError<MacosWebUpdateError>()(
  "MacosWebUpdateError",
  {
    message: Schema.String,
  },
) {}

export interface WebBundleFileEntry {
  readonly path: string;
  readonly sha256: string;
  readonly size: number;
}

export interface WebBundleInventory {
  readonly files: ReadonlyArray<WebBundleFileEntry>;
  readonly bundleHash: string;
  readonly indexSha256: string;
  readonly totalBytes: number;
}

export interface BuildMacosWebUpdateInput {
  readonly webDir: string;
  readonly outputDir: string;
  readonly updateUrl: string;
  readonly allowLocalHttp: boolean;
  readonly version: string;
  readonly commit: string;
  readonly createdAt: string;
  readonly minBridgeVersion: number;
}

export interface WriteMacosWebMetaInput {
  readonly webDir: string;
  readonly metaPath: string;
  readonly version: string;
  readonly commit: string;
  readonly createdAt: string;
  readonly bridgeVersion: number;
}

/** Keep path filtering byte-for-byte consistent with clients/macos/helper/ota.go. */
export function isIncludedMacosWebPath(relativePosixPath: string): boolean {
  if (!relativePosixPath || relativePosixPath.startsWith("/")) return false;
  if (relativePosixPath === "rtc" || relativePosixPath.startsWith("rtc/")) return false;
  const segments = relativePosixPath.split("/");
  for (const segment of segments) {
    if (!segment || segment === "." || segment === ".." || segment.startsWith(".")) {
      return false;
    }
    if (!SAFE_SEGMENT_PATTERN.test(segment)) {
      return false;
    }
  }
  const base = segments.at(-1)!;
  if (EXCLUDED_EXT_PATTERN.test(base) || TAILCAT_WASM_PATTERN.test(base)) {
    return false;
  }
  return true;
}

function isSkippedMacosWebDirectory(relativePosixPath: string): boolean {
  if (relativePosixPath === "rtc" || relativePosixPath.startsWith("rtc/")) return true;
  const segments = relativePosixPath.split("/");
  return segments.some(
    (segment) =>
      !segment ||
      segment === "." ||
      segment === ".." ||
      segment.startsWith(".") ||
      !SAFE_SEGMENT_PATTERN.test(segment),
  );
}

const hashBytes = Effect.fn("macosWebUpdate.hashBytes")(function* (bytes: Uint8Array) {
  return Hex.encode(yield* (yield* Digest.Digest).digest(Digest.sha256, bytes));
});

const validateCreatedAt = (createdAt: string) =>
  Effect.suspend(() => {
    if (!CREATED_AT_PATTERN.test(createdAt) || !Number.isFinite(Date.parse(createdAt))) {
      return Effect.fail(
        new MacosWebUpdateError({
          message: "created-at must be a fixed UTC ISO timestamp, e.g. 2026-12-22T12:00:00.000Z.",
        }),
      );
    }
    return Effect.succeed(createdAt);
  });

const validateVersion = (version: string) =>
  Effect.suspend(() => {
    const trimmed = version.trim();
    if (!trimmed || trimmed.length > 64) {
      return Effect.fail(
        new MacosWebUpdateError({
          message: "version must be a non-empty string up to 64 characters.",
        }),
      );
    }
    return Effect.succeed(trimmed);
  });

const validateUpdateUrl = (updateUrl: string, allowLocalHttp: boolean) =>
  Effect.try({
    try: () => {
      const resolved = resolveT3liteUpdateUrl(updateUrl, allowLocalHttp);
      if (!resolved) throw new Error("An explicit update-url is required.");
      const parsed = new URL(resolved);
      if (!MANIFEST_PATH_PATTERN.test(parsed.pathname)) {
        throw new Error(
          "update-url must use a /<prefix>/macos/manifest.json path, e.g. /updates/macos/manifest.json.",
        );
      }
      return resolved;
    },
    catch: (cause) =>
      new MacosWebUpdateError({
        message: cause instanceof Error ? cause.message : "Invalid update URL.",
      }),
  });

const validateBridgeVersion = (bridgeVersion: number, label: string) =>
  Effect.suspend(() => {
    if (!Number.isInteger(bridgeVersion) || bridgeVersion < 1) {
      return Effect.fail(
        new MacosWebUpdateError({
          message: `${label} must be an integer >= 1.`,
        }),
      );
    }
    return Effect.succeed(bridgeVersion);
  });

interface CollectedEntry {
  readonly path: string;
  readonly fullPath: string;
}

export const computeWebBundleInventory = Effect.fn("macosWebUpdate.computeWebBundleInventory")(
  function* (webDir: string) {
    const fs = yield* FileSystem.FileSystem;
    const path = yield* Path.Path;
    const rootReal = yield* fs.realPath(webDir);
    const rootStat = yield* fs.stat(rootReal);
    if (rootStat.type !== "Directory") {
      return yield* new MacosWebUpdateError({
        message: "web-dir must be a directory.",
      });
    }

    const collected: Array<CollectedEntry> = [];
    const seenLower = new Map<string, string>();

    const pendingDirs: Array<{ readonly dirReal: string; readonly relDir: string }> = [
      { dirReal: rootReal, relDir: "" },
    ];
    while (pendingDirs.length > 0) {
      const { dirReal, relDir } = pendingDirs.pop()!;
      const names = yield* fs.readDirectory(dirReal).pipe(
        Effect.mapError(
          () =>
            new MacosWebUpdateError({
              message: `Failed to read directory: ${relDir || "."}`,
            }),
        ),
      );
      names.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));

      for (const name of names) {
        const relPosix = relDir ? `${relDir}/${name}` : name;
        const candidate = path.join(dirReal, name);
        const isSymlink = yield* fs.readLink(candidate).pipe(
          Effect.as(true),
          Effect.orElseSucceed(() => false),
        );
        if (isSymlink) {
          if (!isIncludedMacosWebPath(relPosix)) continue;
          return yield* new MacosWebUpdateError({
            message: `Web bundle entries must be regular files (no symlinks): ${relPosix}`,
          });
        }
        const stat = yield* fs.stat(candidate).pipe(
          Effect.mapError(
            () =>
              new MacosWebUpdateError({
                message: `Failed to inspect path: ${relPosix}`,
              }),
          ),
        );

        if (stat.type === "Directory") {
          if (isSkippedMacosWebDirectory(relPosix)) continue;
          if (!SAFE_SEGMENT_PATTERN.test(name)) {
            return yield* new MacosWebUpdateError({
              message: `Unsafe directory name in web-dir: ${relPosix}`,
            });
          }
          const realChild = yield* fs.realPath(candidate).pipe(
            Effect.mapError(
              () =>
                new MacosWebUpdateError({
                  message: `Failed to resolve directory: ${relPosix}`,
                }),
            ),
          );
          const within = path.relative(rootReal, realChild);
          if (!within || path.isAbsolute(within) || within.startsWith("..")) {
            return yield* new MacosWebUpdateError({
              message: `Directory escapes web-dir: ${relPosix}`,
            });
          }
          pendingDirs.push({ dirReal: realChild, relDir: relPosix });
          continue;
        }

        if (!isIncludedMacosWebPath(relPosix)) continue;

        if (stat.type !== "File") {
          return yield* new MacosWebUpdateError({
            message: `Web bundle entries must be regular files (no symlinks): ${relPosix}`,
          });
        }

        const realFile = yield* fs.realPath(candidate).pipe(
          Effect.mapError(
            () =>
              new MacosWebUpdateError({
                message: `Failed to resolve file: ${relPosix}`,
              }),
          ),
        );
        const within = path.relative(rootReal, realFile);
        if (!within || path.isAbsolute(within) || within.startsWith("..")) {
          return yield* new MacosWebUpdateError({
            message: `File escapes web-dir: ${relPosix}`,
          });
        }

        const lower = relPosix.toLowerCase();
        const existing = seenLower.get(lower);
        if (existing !== undefined) {
          return yield* new MacosWebUpdateError({
            message: `Case-insensitive path collision: ${existing} and ${relPosix}`,
          });
        }
        seenLower.set(lower, relPosix);
        collected.push({ path: relPosix, fullPath: realFile });
      }
    }

    collected.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));

    const files: Array<WebBundleFileEntry> = [];
    let totalBytes = 0;
    let indexSha256 = "";
    const digestLines: Array<string> = [];

    for (const entry of collected) {
      const bytes = yield* fs.readFile(entry.fullPath).pipe(
        Effect.mapError(
          () =>
            new MacosWebUpdateError({
              message: `Failed to read web bundle file: ${entry.path}`,
            }),
        ),
      );
      const size = bytes.byteLength;
      const sha256 = yield* hashBytes(bytes);
      files.push({ path: entry.path, sha256, size });
      totalBytes += size;
      if (entry.path === "index.html") {
        indexSha256 = sha256;
      }
      digestLines.push(`${entry.path}\0${sha256}\0${size}\n`);
    }

    if (!indexSha256) {
      return yield* new MacosWebUpdateError({
        message: "web-dir is missing a non-empty index.html.",
      });
    }
    const indexEntry = files.find((f) => f.path === "index.html");
    if (!indexEntry || indexEntry.size <= 0) {
      return yield* new MacosWebUpdateError({
        message: "web-dir is missing a non-empty index.html.",
      });
    }

    const bundleHash = yield* hashBytes(new TextEncoder().encode(digestLines.join("")));
    return {
      files,
      bundleHash,
      indexSha256,
      totalBytes,
    } satisfies WebBundleInventory;
  },
);

const writeCompressed = Effect.fn("macosWebUpdate.writeCompressed")(function* (
  file: string,
  bytes: Uint8Array,
  reuseIfMatching: boolean,
) {
  const fs = yield* FileSystem.FileSystem;
  if (reuseIfMatching) {
    const canReuse = yield* Effect.gen(function* () {
      const rawStat = yield* fs.stat(file);
      const gzStat = yield* fs.stat(`${file}.gz`);
      const brStat = yield* fs.stat(`${file}.br`);
      return (
        rawStat.type === "File" &&
        Number(rawStat.size) === bytes.byteLength &&
        gzStat.type === "File" &&
        Number(gzStat.size) > 0 &&
        brStat.type === "File" &&
        Number(brStat.size) > 0
      );
    }).pipe(Effect.orElseSucceed(() => false));
    if (canReuse) return;
  }

  yield* fs.writeFile(file, bytes);
  const compressed = yield* Effect.try({
    try: () => ({ gzip: NodeZlib.gzipSync(bytes), brotli: NodeZlib.brotliCompressSync(bytes) }),
    catch: () =>
      new MacosWebUpdateError({ message: "Could not precompress public update resources." }),
  });
  yield* fs.writeFile(`${file}.gz`, compressed.gzip);
  yield* fs.writeFile(`${file}.br`, compressed.brotli);
});

/** Caddy fragment for serving the static macOS Web OTA manifest inside /updates/*. */
export function macosWebUpdateCaddyfile(updateUrl: string): string {
  const parsed = new URL(updateUrl);
  if (!MANIFEST_PATH_PATTERN.test(parsed.pathname)) {
    throw new Error(
      "update-url must use a /<prefix>/macos/manifest.json path, e.g. /updates/macos/manifest.json.",
    );
  }
  const prefix = parsed.pathname.replace(/\/macos\/manifest\.json$/, "");
  return `# Add inside \`handle_path ${prefix}/* { route { ... } }\` before \`respond "" 404\`:
@macos_feed {
  path /macos/manifest.json
}
handle @macos_feed {
  header Cache-Control "no-cache"
  header Content-Type application/json
  header Vary "Accept-Encoding"
  @macos_published file {path}
  handle @macos_published {
    file_server {
      precompressed br gzip
    }
  }
  respond "" 204
}
`;
}

export const writeMacosWebMeta = Effect.fn("macosWebUpdate.writeMacosWebMeta")(function* (
  input: WriteMacosWebMetaInput,
) {
  const fs = yield* FileSystem.FileSystem;
  const path = yield* Path.Path;
  const version = yield* validateVersion(input.version);
  const builtAt = yield* validateCreatedAt(input.createdAt);
  const bridgeVersion = yield* validateBridgeVersion(input.bridgeVersion, "bridge-version");
  const inventory = yield* computeWebBundleInventory(input.webDir);
  const meta = {
    schemaVersion: MACOS_OTA_SCHEMA_VERSION,
    bundleHash: inventory.bundleHash,
    indexSha256: inventory.indexSha256,
    version,
    commit: input.commit.trim(),
    builtAt,
    bridgeVersion,
  };
  const encoded = yield* encodeJson(meta);
  yield* fs.makeDirectory(path.dirname(input.metaPath), { recursive: true });
  yield* fs.writeFileString(input.metaPath, encoded);
  return {
    metaPath: input.metaPath,
    bundleHash: inventory.bundleHash,
    indexSha256: inventory.indexSha256,
    fileCount: inventory.files.length,
    totalBytes: inventory.totalBytes,
  };
});

export const buildMacosWebUpdate = Effect.fn("macosWebUpdate.buildMacosWebUpdate")(function* (
  input: BuildMacosWebUpdateInput,
) {
  const updateUrl = yield* validateUpdateUrl(input.updateUrl, input.allowLocalHttp);
  const version = yield* validateVersion(input.version);
  const createdAt = yield* validateCreatedAt(input.createdAt);
  const minBridgeVersion = yield* validateBridgeVersion(
    input.minBridgeVersion,
    "min-bridge-version",
  );
  const fs = yield* FileSystem.FileSystem;
  const path = yield* Path.Path;
  const webRoot = yield* fs.realPath(input.webDir);
  yield* fs.makeDirectory(input.outputDir, { recursive: true });
  const outputRoot = yield* fs.realPath(input.outputDir);
  const outputRelative = path.relative(webRoot, outputRoot);
  if (
    outputRelative === "" ||
    (!path.isAbsolute(outputRelative) && !outputRelative.startsWith(".."))
  ) {
    return yield* new MacosWebUpdateError({
      message: "Keep the publication directory outside the web directory.",
    });
  }

  const inventory = yield* computeWebBundleInventory(webRoot);
  const assetBaseUrl = updateUrl.replace(/\/macos\/manifest\.json$/, "/assets");
  const assetsDir = path.join(outputRoot, "assets");
  yield* fs.makeDirectory(assetsDir, { recursive: true });

  const writtenHashes = new Set<string>();
  for (const file of inventory.files) {
    if (writtenHashes.has(file.sha256)) continue;
    writtenHashes.add(file.sha256);
    const bytes = yield* fs.readFile(path.join(webRoot, ...file.path.split("/")));
    yield* writeCompressed(path.join(assetsDir, file.sha256), bytes, true);
  }

  const payload = {
    schemaVersion: MACOS_OTA_SCHEMA_VERSION,
    bundleHash: inventory.bundleHash,
    indexSha256: inventory.indexSha256,
    version,
    commit: input.commit.trim(),
    createdAt,
    minBridgeVersion,
    assetBaseUrl,
    totalBytes: inventory.totalBytes,
    files: inventory.files,
  };
  const identity = yield* hashBytes(new TextEncoder().encode(yield* encodeJson(payload)));
  // Deterministic UUID v8 matching build-mobile-update.ts.
  const id = `${identity.slice(0, 8)}-${identity.slice(8, 12)}-8${identity.slice(13, 16)}-${((parseInt(identity[16]!, 16) & 3) | 8).toString(16)}${identity.slice(17, 20)}-${identity.slice(20, 32)}`;
  const manifest = { id, ...payload };

  const manifestDir = path.join(outputRoot, "macos");
  yield* fs.makeDirectory(manifestDir, { recursive: true });
  const manifestPath = path.join(manifestDir, "manifest.json");
  yield* writeCompressed(manifestPath, new TextEncoder().encode(yield* encodeJson(manifest)), false);
  yield* fs.writeFileString(
    path.join(outputRoot, "Caddyfile.macos.fragment"),
    macosWebUpdateCaddyfile(updateUrl),
  );

  return {
    id,
    bundleHash: inventory.bundleHash,
    manifestPath,
    assetCount: writtenHashes.size,
    totalBytes: inventory.totalBytes,
  };
});

const parsePositiveInt = (raw: string, flagName: string) =>
  Effect.suspend(() => {
    if (!POSITIVE_INT_PATTERN.test(raw.trim())) {
      return Effect.fail(
        new MacosWebUpdateError({
          message: `${flagName} must be an integer >= 1.`,
        }),
      );
    }
    return Effect.succeed(Number.parseInt(raw.trim(), 10));
  });

const command = Command.make(
  "build-macos-web-update",
  {
    webDir: Flag.String("web-dir"),
    writeMeta: Flag.String("write-meta").pipe(Flag.withDefault("")),
    outputDir: Flag.String("output-dir").pipe(Flag.withDefault("")),
    updateUrl: Flag.String("update-url").pipe(Flag.withDefault("")),
    allowLocalHttp: Flag.Boolean("allow-local-http").pipe(Flag.withDefault(false)),
    version: Flag.String("version"),
    commit: Flag.String("commit").pipe(Flag.withDefault("")),
    createdAt: Flag.String("created-at").pipe(Flag.withDefault("")),
    minBridgeVersion: Flag.String("min-bridge-version").pipe(Flag.withDefault("1")),
    bridgeVersion: Flag.String("bridge-version").pipe(Flag.withDefault("1")),
  },
  (flags) =>
    Effect.gen(function* () {
      const createdAt =
        flags.createdAt.trim() || DateTime.formatIso(yield* DateTime.now);
      if (flags.writeMeta.trim()) {
        const bridgeVersion = yield* parsePositiveInt(flags.bridgeVersion, "bridge-version");
        const result = yield* writeMacosWebMeta({
          webDir: flags.webDir,
          metaPath: flags.writeMeta.trim(),
          version: flags.version,
          commit: flags.commit,
          createdAt,
          bridgeVersion,
        });
        yield* Effect.logInfo(result);
        return;
      }
      if (!flags.outputDir.trim() || !flags.updateUrl.trim()) {
        return yield* new MacosWebUpdateError({
          message: "--output-dir and --update-url are required unless --write-meta is set.",
        });
      }
      const minBridgeVersion = yield* parsePositiveInt(
        flags.minBridgeVersion,
        "min-bridge-version",
      );
      const result = yield* buildMacosWebUpdate({
        webDir: flags.webDir,
        outputDir: flags.outputDir.trim(),
        updateUrl: flags.updateUrl.trim(),
        allowLocalHttp: flags.allowLocalHttp,
        version: flags.version,
        commit: flags.commit,
        createdAt,
        minBridgeVersion,
      });
      yield* Effect.logInfo(result);
    }),
);

if (import.meta.main) {
  Command.run(command, { version: "0.0.0" }).pipe(
    Effect.provide([NodeServices.layer, NodeCrypto.layer]),
    NodeRuntime.runMain,
  );
}

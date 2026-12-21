#!/usr/bin/env node
import * as NodeRuntime from "@effect/platform-node/NodeRuntime";
import * as NodeServices from "@effect/platform-node/NodeServices";
import * as Config from "effect/Config";
import * as Effect from "effect/Effect";
import * as FileSystem from "effect/FileSystem";
import * as Path from "effect/Path";
import * as Schema from "effect/Schema";
import { Command, Flag } from "effect/cli";
import { ChildProcess, ChildProcessSpawner } from "effect/process";

const GO_VERSION = "go1.27.4";
const MOBILE_VERSION = "v0.0.0-20261210021432-8278c22f72ca";
const TAGS =
  "ts_omit_logtail,ts_omit_netlog,ts_omit_portmapper,ts_omit_clientmetrics,ts_omit_usermetrics";

export class TailcatBuildError extends Schema.TaggedError<TailcatBuildError>()(
  "TailcatBuildError",
  {
    detail: Schema.String,
  },
) {
  override get message(): string {
    return this.detail;
  }
}

export const buildTailcat = Effect.fn("buildTailcat")(function* (input: {
  readonly target: "host" | "darwin-arm64" | "windows-amd64" | "android" | "ios" | "all";
  readonly androidSdk: string;
  readonly androidNdk: string;
}) {
  const fs = yield* FileSystem.FileSystem;
  const path = yield* Path.Path;
  const spawner = yield* ChildProcessSpawner.ChildProcessSpawner;
  const root = yield* path.fromFileUrl(new URL("../", import.meta.url));
  const source = path.join(root, "packages/tailcat");
  const native = path.join(root, "clients/mobile/modules/t3-tailcat");
  const tools = path.join(source, ".tools");
  const inheritedPath = yield* Config.String("PATH").pipe(Config.withDefault(""));
  const env = { GOTOOLCHAIN: GO_VERSION, GOWORK: "off" };
  const run = Effect.fn("buildTailcat.command")(function* (
    command: string,
    args: string[],
    extra: Record<string, string> = {},
  ) {
    const child = yield* spawner.spawn(
      ChildProcess.make(command, args, {
        cwd: source,
        env: { ...env, ...extra },
        extendEnv: true,
        stdout: "inherit",
        stderr: "inherit",
      }),
    );
    const code = Number(yield* child.exitCode);
    if (code !== 0)
      return yield* new TailcatBuildError({
        detail: `${command} failed with exit code ${code}. Install the required Go, JDK/Android SDK/NDK or Xcode dependencies; no fallback artifact was generated.`,
      });
  });
  yield* run("go", ["version"]);
  const hosts =
    input.target === "host" || input.target === "all"
      ? ["darwin-arm64", "windows-amd64"]
      : input.target === "darwin-arm64" || input.target === "windows-amd64"
        ? [input.target]
        : [];
  for (const host of hosts) {
    const [os, arch] = host.split("-");
    const dir = path.join(source, "bin", host);
    yield* fs.makeDirectory(dir, { recursive: true });
    yield* run(
      "go",
      [
        "build",
        "-mod=readonly",
        "-trimpath",
        `-tags=${TAGS}`,
        "-ldflags=-s -w -buildid=",
        "-o",
        path.join(dir, os === "windows" ? "t3-tailcat.exe" : "t3-tailcat"),
        "./cmd/t3-tailcat",
      ],
      { CGO_ENABLED: "0", GOOS: os!, GOARCH: arch! },
    );
  }
  if (input.target === "android" || input.target === "ios" || input.target === "all") {
    yield* fs.makeDirectory(tools, { recursive: true });
    yield* run(
      "go",
      [
        "install",
        `golang.org/x/mobile/cmd/gomobile@${MOBILE_VERSION}`,
        `golang.org/x/mobile/cmd/gobind@${MOBILE_VERSION}`,
      ],
      { GOBIN: tools },
    );
    const mobileEnv = { PATH: `${tools}${path.sep === "\\" ? ";" : ":"}${inheritedPath}` };
    if (input.target === "android" || input.target === "all") {
      const sdk =
        input.androidSdk ||
        (yield* Config.String("ANDROID_HOME").pipe(Config.withDefault(""))) ||
        (yield* Config.String("ANDROID_SDK_ROOT").pipe(Config.withDefault("")));
      if (!sdk)
        return yield* new TailcatBuildError({
          detail: "Android SDK missing. Set ANDROID_HOME or pass --android-sdk.",
        });
      const ndk =
        input.androidNdk ||
        (yield* Config.String("ANDROID_NDK_HOME").pipe(Config.withDefault(""))) ||
        path.join(sdk, "ndk", "27.1.12297006");
      if (!(yield* fs.exists(path.join(ndk, "source.properties"))))
        return yield* new TailcatBuildError({
          detail:
            "Android NDK 27.1.12297006 missing. Install it with sdkmanager or pass --android-ndk.",
        });
      const out = path.join(native, "android/libs");
      yield* fs.makeDirectory(out, { recursive: true });
      yield* run(
        path.join(tools, "gomobile"),
        [
          "bind",
          "-target=android/arm64,android/amd64",
          "-androidapi=24",
          "-javapkg=com.t3tools.tailcat",
          "-trimpath",
          `-tags=${TAGS}`,
          "-ldflags=-s -w -buildid=",
          `-o=${path.join(out, "tailcat.aar")}`,
          "./mobile",
        ],
        { ...mobileEnv, ANDROID_HOME: sdk, ANDROID_NDK_HOME: ndk },
      );
    }
    if (input.target === "ios" || input.target === "all") {
      const out = path.join(native, "ios/Frameworks");
      yield* fs.makeDirectory(out, { recursive: true });
      yield* run(
        path.join(tools, "gomobile"),
        [
          "bind",
          "-target=ios,iossimulator",
          "-iosversion=18.0",
          "-trimpath",
          `-tags=${TAGS}`,
          "-ldflags=-s -w -buildid=",
          `-o=${path.join(out, "Tailcat.xcframework")}`,
          "./mobile",
        ],
        mobileEnv,
      );
    }
  }
  yield* Effect.log(
    "Tailcat build completed. Generated binaries and native frameworks are ignored by git.",
  );
}, Effect.scoped);

const command = Command.make(
  "build-tailcat",
  {
    target: Flag.Literals("target", [
      "host",
      "darwin-arm64",
      "windows-amd64",
      "android",
      "ios",
      "all",
    ]).pipe(Flag.withDefault("host")),
    androidSdk: Flag.String("android-sdk").pipe(Flag.withDefault("")),
    androidNdk: Flag.String("android-ndk").pipe(Flag.withDefault("")),
  },
  buildTailcat,
);

if (import.meta.main) {
  Command.run(command, { version: "0.0.0" }).pipe(
    Effect.provide(NodeServices.layer),
    NodeRuntime.runMain,
  );
}

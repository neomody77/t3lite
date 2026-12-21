# t3lite self-hosted mobile updates

The React Native shell can download compatible JS/Hermes bundles and public assets from a self-hosted Expo Updates v1 feed. Builds default to updates disabled. Set `T3LITE_UPDATE_URL` explicitly when building a **Release** APK/IPA; the selected deployment URL is `https://updates.example.com/updates/manifest`. This URL is configuration, not an app default. `T3CODE_MOBILE_UPDATES_ENABLED`, EAS and Observe variables cannot enable the feed. No EAS account/project, update daemon or cloud publishing service is required.

An APK already built with updates disabled cannot acquire this feature through JS. Expo Go, Metro and debug development clients do not prove OTA operation. Tailcat/native module changes, native dependency changes, permissions, package IDs, schemes, config plugins and a changed update source require rebuilding the shell. Ordinary JS and imported content assets can update without replacing it when the native fingerprint is unchanged.

## Reusing an isolated build snapshot

Keep the native shell pinned, but refresh the JS workspace as a unit. Before accepting an incremental QA APK or OTA, compare the source hashes of the app, `packages/contracts/src` and `packages/client-runtime/src` with the intended checkout. For QA builds also verify the modules in the generated Metro source map, not just the screen component. Keep source maps private. An unchanged native fingerprint does not prove the decoder knows a new optional field.

For native agent details, open a running task after its first tool finishes. Check that each matched start and finish renders as one tool row with a timestamp and status. Expand a synthetic Read and Bash: verify the file/range and command against the fixture, including distinct result text. Check reverse-order finishes for two same-name calls, sibling isolation and result arrival without reopening the view. Also test a child with only cumulative `task_progress` updates: a count is not a call and must not offer a duplicate-label disclosure. If a known detailed fixture only shows labels, check the bundled decoder for `activitySteps[].detail`.

Tool previews are bounded conversation data visible to readers of the parent thread, not diagnostic logs. Use synthetic inputs and outputs for QA. A provider may omit details; older saved events cannot reconstruct missing arguments or output from counters.

## Android background connection checks

Removing a task from Recents is different from force-stopping the app. For an opted-in user, the foreground connection service must not stop just because the activity task disappeared (`android:stopWithTask="false"`). This service shares the existing React runtime; it is not a second independent connection. It does not promise to survive a process kill, device reboot, system Stop, or OEM battery restrictions. Do not use sticky restart loops or automatic permission changes to override those controls.

A manifest or notification drawable change requires a new APK, not an OTA. For a release check, inspect the merged manifest and use a paired test device: enable the setting, go Home, remove the task from Recents, and verify the task is gone while the service and notification remain. Check real server traffic or a received event, not just the icon. Reopen and verify there is no second live session. The notification Stop action must disable background connections, and disabled must stay disabled on the next launch. Do not use `force-stop` to simulate removing a task.

## Build and export locally

Use the same app variant and native configuration for the shell and each export. Enabling the feed forces `runtimeVersion: { policy: "fingerprint" }`, even for the development identity and regardless of `MOBILE_VERSION_POLICY`. Keep the native directories/configuration consistent with the installed shell when resolving the fingerprint; do not switch the SDK's managed/generic workflow between build and export.

```sh
# In apps/mobile, before building the Release shell using the normal local native tooling:
export APP_VARIANT=preview
export T3LITE_UPDATE_URL=https://updates.example.com/updates/manifest

# After the native configuration is finalized, resolve with the installed SDK:
node node_modules/expo-updates/bin/cli.js runtimeversion:resolve --platform android > /absolute/local/runtime-android.json

# Export every required public asset, not only an asset-map or source map:
EXPO_NO_TELEMETRY=1 node node_modules/expo/bin/cli export --platform android --output-dir /absolute/local/export-android
```

Use the resolved JSON's `runtimeVersion` (40 lowercase hex digits), and verify that it equals the installed shell's native runtime. Never substitute the application version or invent a hash. Resolve again after modifying native inputs; a different fingerprint needs a new APK. JS files are not fingerprint inputs; app icon/font/native configuration assets can be native inputs. Do not ignore native sources to force compatibility.

From the repository root, build a publication directory locally:

```sh
node scripts/build-mobile-update.ts \
  --export-dir /absolute/local/export-android \
  --output-dir /absolute/local/publish \
  --update-url https://updates.example.com/updates/manifest \
  --runtime-version <resolved-native-fingerprint> \
  --platform android --app-variant preview \
  --created-at 2026-12-13T12:00:00.000Z
```

Choose one UTC timestamp **after the shell/current update was built** and retain it for the release; the example date is not a suggested production release time. The command produces `<runtime>/<platform>/manifest.json`, content-addressed `assets/<sha256>`, `.br`/`.gz` sidecars, and `Caddyfile.fragment`. The same inputs produce the same UUID, timestamp, hashes and manifest bytes. Export/build iOS separately with its own resolved fingerprint and reuse the output directory to retain both platforms/runtimes. Standard Expo `assets/<32-hex-hash>` resources and one platform launch bundle are supported; unsupported export layouts fail explicitly.

Only metadata-referenced public assets and the launch bundle are copied. Source maps, `.env`, source trees and signing keys are not publication inputs. Any `EXPO_PUBLIC_*` values used by application JS are public bundle content by design: never place secrets there. The generator does not read repository environment files or upload anything.

## Serve with existing Caddy

Insert the generated fragment in the `updates.example.com` site **before** generic GET/HEAD handlers and the reverse-proxy fallback. The site can use `/data/t3lite` for its landing page/downloads; the fragment uses `/data/t3lite/updates` as its separate publication root. Validate/adapt against the installed Caddy before applying it. Copy generated assets and compressed sidecars first, then replace each manifest and its sidecars together. Do not publish the synthetic fixtures used by tests. Retain prior runtime directories and hashed assets; publish an older good JS bundle as a new release/timestamp if a rollback is needed.

Caddy serves only a hash asset path or the exact `/updates/manifest` endpoint. Asset requests stay static even when Expo sends platform/runtime headers. Assets use `Cache-Control: public, max-age=31536000, immutable`; manifests use `no-cache`, `Vary: Expo-Platform, Expo-Runtime-Version, Accept-Encoding`, and Caddy's ETag/conditional handling. `precompressed br gzip` serves files compressed on the build machine. No runtime compilation, compression, unpacking, directory scan, Node, Expo or EAS process runs on the gateway. Do not add access/request-header logging for this feed.

The manifest request carries `Expo-Platform: android|ios`, `Expo-Runtime-Version: <native fingerprint>` and `Expo-Protocol-Version: 1`. Valid platform/runtime headers rewrite to the prebuilt manifest. A missing runtime/platform publication responds **204, empty body, `Expo-Protocol-Version: 1`**, which both SDK 58 native downloaders parse as no update. Invalid headers/paths receive 404. A published manifest responds JSON with protocol headers, a UUID, `createdAt`, the exact runtime, launch asset and asset list. Asset `key` preserves Expo's original resource hash for React Native lookup; `hash` is base64url SHA256 of the uncompressed bytes, and the URL contains its hex SHA256.

The native client also sends its current update ID, but Caddy need not inspect it. Serving the same fixed manifest is correct: SDK 58's native selection policy requires a strictly newer `createdAt` than the launched update (and rejects previously failed updates). The running release therefore reports no update without downloading its assets again. No custom JSON "no update" response or mutable per-request manifest is used.

## App behavior and verification

About offers **Check for updates** only when a configured native Release shell supports it. Checking downloads a compatible update; **Restart to apply update** asks for confirmation and flushes drafts/outbox before reloading. A failed check/download/save/reload displays a generic local error and leaves chat usable. There are no startup/foreground checks, mandatory upgrades, logins, cache clearing or custom recovery overrides. The SDK keeps its embedded/native recovery path and available cached launch fallback. A downloaded update can launch on the next normal app start, even if an immediate restart was declined.

No update telemetry, tracing, statistics or source-map upload is added. Native update requests target the configured host only. SDK 58 normally adds an installation ID and previous fatal-error text; native `requestHeaders` override `EAS-Client-ID` and `Expo-Fatal-Error` to empty on both platforms. Build/fingerprint with these settings. No update signing private/shared key is embedded or generated; this minimal mode trusts the explicitly configured HTTPS origin. Adding offline manifest signing later requires a public certificate in the shell and a separate local release signing step.

For an isolated device test only, `T3LITE_UPDATE_ALLOW_LOCAL_HTTP=1` permits `http://127.0.0.1:<port>/updates/manifest`, `localhost` or `[::1]`; it does not permit public/LAN HTTP. An Android `adb reverse` can connect device loopback to a local Caddy instance. Use the same URL/configuration in the test shell and export. Never substitute a debug Metro launch for a Release OTA test.

Focused tests cover configuration gates, incompatible runtimes, failures, deterministic manifests, resource references, precompression and unsafe paths. Native acceptance still needs: install one new Release shell; apply a visible JS-only update; verify the new update after a cold start; repeat with the same manifest; go offline and relaunch; and verify that a different runtime is unavailable. Unit tests and a valid UI checklist record do not establish native OTA or visual acceptance.

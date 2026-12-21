# T3 Tailcat native transport

This adapter embeds Tailcat's Go userspace WireGuard and NAT traversal data plane. It does not need a Tailscale account, system VPN, cloud registration, or a platform-specific Tailscale SDK. The host exposes one TCP service to a numeric loopback target. T3 pairing and session authentication still protect that service.

The host identity, preshared key and complete relay region are generated locally and stored in the caller's private state directory. The default bootstrap relay is Tailscale's public NYC DERP region. Full relay details travel in the capability address, so startup never fetches a DERP map. Public DERP/STUN and DNS are network infrastructure; relay operators still observe connection metadata. Debug logs and Tailscale logtail, netlog, port mapping and client/user metrics are disabled in release builds. Never publish a `tc…` address: it includes the preshared key.

## Build

From the repository root, with the repository's Node dependencies installed:

```sh
node scripts/build-tailcat.ts --target host
node scripts/build-tailcat.ts --target android --android-sdk /path/to/android-sdk
node scripts/build-tailcat.ts --target ios
```

The script pins Go 1.27.4 and gomobile/gobind `v0.0.0-20261210021432-8278c22f72ca`; `go.mod`/`go.sum` pin Tailcat commit `4b79d11c8ee9ea1010007a5b50a8dd6ad04f20b2` and its dependencies. Go's automatic toolchain download must be enabled. Android requires a JDK, SDK and NDK 27.1.12297006 (override using `--android-ndk` or `ANDROID_NDK_HOME`). iOS requires macOS and Xcode. Missing tools fail the build; the adapter has no substitute transport.

Generated outputs are ignored by git:

- `bin/darwin-arm64/t3-tailcat` and `bin/windows-amd64/t3-tailcat.exe` under this package; `--target host` cross-compiles both.
- `apps/mobile/modules/t3-tailcat/android/libs/tailcat.aar`, containing arm64-v8a and x86_64, Android API 24 minimum.
- `apps/mobile/modules/t3-tailcat/ios/Frameworks/Tailcat.xcframework`, containing iOS device and simulator slices, iOS 18 minimum.

Build the native artifact before CocoaPods/Gradle resolves the Expo module. Rebuild the app after changing Go or native module code. Include this package's `LICENSE` and `NOTICE` alongside every distributed helper and native library. Native module discovery requires an Expo development or release build; Expo Go cannot supply the transport.

## Helper protocol

Run `t3-tailcat` with no arguments. Send one JSON object per stdin line; keep stdin open for the process lifetime:

```json
{
  "type": "serve",
  "target": "127.0.0.1:3773",
  "stateDir": "/absolute/private/tailcat",
  "servicePort": 3773
}
```

The first successful stdout event is `{ "type": "ready", "address": "tc…", "servicePort": 3773 }`. `status` produces `{ "type": "status", "state": "ready", "servicePort": 3773 }`; `close` produces `{ "type": "closed" }` and exits. EOF and SIGTERM also stop the helper and all forwarded sockets. Failures are JSON `error` events with a static `code` and `message`; errors never include keys or addresses. The helper does not log secrets to stderr or receive them in argv. Corrupt state fails closed instead of silently replacing the identity. POSIX permissions are 0700/0600; Windows uses a protected DACL for the current user's SID.

The Expo module `T3Tailcat` exposes `createIdentity`, `open`, `close`, and `path` through the TypeScript definition in its module directory. `open` verifies the remote service before returning an HTTP loopback URL. The caller stores the identity in SecureStore and closes/reopens handles when the app or network lifecycle requires it. Socket streams carry HTTP and WebSocket bytes unchanged. An address grants transport admission; it does not replace T3 authentication.

The shared client [transport adapter](../client-runtime/src/connection/transport.ts) supplies the existing resolver with one HTTP/WS endpoint and an owned transport lease. Bearer/DPoP authorization, tickets, guest permissions and all existing RPC/HTTP contracts remain unchanged: terminal and filetree RPC use the active socket; attachment URLs resolve against that same connection's HTTP origin. Profiles never persist the random loopback port or the pairing code. SecureStore keeps a stable native identity per saved connection, separate from T3 pairing/DPoP credentials. The legacy global native identity is retained but no longer reused across clients; normal close preserves identities, and explicit removal clears only that connection's address and identity. Pairing closes its temporary proxy before runtime registration; active, warm and preflight runtime leases share a native proxy for the same saved connection.

Each environment may keep an active route and one warm spare, with at most one Tailcat route. A spare verifies its own environment and authorization and retains its transport, but opens no business RPC session. Promotion obtains a fresh ticket and WS handshake; existing subscription replay/cursors handle recovery, so this is not seamless socket or PTY migration. Warm checks back off on failures; the supervisor retains its existing preferred-route cooldown. Suspending client connection activity releases local active and warm resources and pauses retries while preserving the user's desired connection state. It never sends backend task or terminal stop commands.

A plain browser cannot load the Go/native transport. Web and desktop clients retain their existing HTTP/HTTPS routes; selecting Tailcat without its native gateway reports unsupported. No public-origin fallback is synthesized from a failed Tailcat route; only separately configured, independently authorized routes can take over. The host keeps its existing listener behind the helper's loopback forwarding.

## Test

```sh
cd packages/tailcat
GOTOOLCHAIN=go1.27.4 go test -race -tags=ts_omit_logtail,ts_omit_netlog,ts_omit_portmapper,ts_omit_clientmetrics,ts_omit_usermetrics ./...
```

The integration test runs its own TLS DERP relay on loopback and exercises actual WireGuard, host forwarding, native API forwarding, HTTP, large binary WebSocket frames, port rejection, close and address stability. It does not contact a public relay. Tests also cover TCP half-close, concurrent close, atomic first-start identity publication and loopback target validation.

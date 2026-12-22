# t3lite self-hosted macOS Web OTA updates

The macOS shell (`T3Lite.app`) embeds a static copy of `clients/web` and serves it from the Go helper (`t3lite-mac-helper`) over loopback HTTP. When built with an explicit HTTPS feed URL, the helper can check a static Caddy manifest, reuse unchanged local files by SHA-256, download only changed/new assets, verify the canonical bundle hash, and atomically swap the served web directory without restarting the helper or clearing `localStorage`/`IndexedDB`/cookies.

Updates default to disabled unless `T3LITE_MACOS_UPDATE_URL` is configured when building `T3Lite.app` (via `--update-url`, environment variable, or gitignored `.env.local`). Only the Web layer updates over OTA; Swift shell, Go helper, Tailcat, and native bridge changes still require reinstalling `T3Lite.app`.

## Configure and build `T3Lite.app`

Set the feed URL in your gitignored `.env.local` or pass it explicitly to `clients/macos/build.sh`:

```sh
# Option 1: in repo root .env.local (gitignored)
T3LITE_MACOS_UPDATE_URL=https://updates.example.com/updates/macos/manifest.json

# Option 2: pass explicitly when building/installing
bash clients/macos/build.sh --install \
  --update-url https://updates.example.com/updates/macos/manifest.json
```

`build.sh` validates the URL (HTTPS only; no credentials, query, or fragment; no official upstream hosts), writes `Contents/Resources/web-meta.json` containing the canonical `bundleHash`, `indexSha256`, version, commit, build timestamp, and `bridgeVersion`, and embeds `T3LiteWebUpdateURL` into `Contents/Info.plist` before signing.

For isolated loopback testing only, set `T3LITE_MACOS_UPDATE_ALLOW_LOCAL_HTTP=1` alongside `http://127.0.0.1:<port>/updates/macos/manifest.json`. Public or LAN HTTP URLs are rejected.

## Build and publish a static Web OTA release

Use `scripts/build-macos-web-update.ts` on the build machine. No Node, compression, or scanning process runs on the gateway.

```sh
node scripts/build-macos-web-update.ts \
  --web-dir clients/macos/dist/T3Lite.app/Contents/Resources/web \
  --output-dir /absolute/local/macos-publish \
  --update-url https://updates.example.com/updates/macos/manifest.json \
  --version 0.1.0 \
  --commit "$(git rev-parse --short HEAD)" \
  --created-at "$(date -u +%Y-%m-%dT%H:%M:%S.000Z)" \
  --min-bridge-version 1
```

This generates:

- `<output-dir>/assets/<sha256>` (plus `.gz` and `.br` sidecars) shared with mobile content-addressed assets
- `<output-dir>/macos/manifest.json` (plus `.gz` and `.br` sidecars)
- `<output-dir>/Caddyfile.macos.fragment`

Excluded paths match the Go helper byte-for-byte: dot-prefixed files/directories (`.vite`, `.well-known`, `.DS_Store`, `.env*`), `rtc/`, `*.map`, `*.pem`, `*.key`, and `*tailcat*.wasm`.

### Serve with existing Caddy

Inside the existing `handle_path /updates/* { route { ... } }` block in Caddy (before `respond "" 404`), insert the generated `@macos_feed` fragment:

```caddyfile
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
```

When deploying:

1. Copy `<output-dir>/assets/*` into `/data/t3lite/updates/assets/` **without** `--delete`, so existing mobile and prior web assets remain intact.
2. Atomically replace `manifest.json`, `manifest.json.gz`, and `manifest.json.br` inside `/data/t3lite/updates/macos/`.
3. Validate and reload Caddy only when modifying the Caddyfile.

## Compatibility, upgrade safety, and rollback

- **Canonical hash & differential downloads**: Both publisher and Go helper compute `bundleHash` as the SHA-256 of sorted `<relPosixPath>\0<fileSha256>\0<size>\n`. On update, the helper copies verified matching files from the active OTA directory or bundled `Resources/web` and fetches only missing/changed files over same-origin HTTPS.
- **Native bridge version**: If a manifest sets `minBridgeVersion` higher than the installed helper's `bridgeVersion` (`1`), the client reports the update as incompatible and refuses to download it.
- **Reinstall safety**: `state.json` records `baseBundledHash` and `baseBridgeVersion`. Reinstalling a newer `T3Lite.app` automatically invalidates and prunes stale OTA caches from the previous app bundle.
- **Downgrade prevention & rollback**: Updates only apply when `bundleHash` differs and `createdAt` is strictly newer than the currently running bundle. To roll back, republish the last known-good web directory with a newer `--created-at` timestamp.
- **Runtime fallback**: Settings → About shows **Reset to bundled** whenever an OTA bundle is active, allowing immediate fallback to the app bundle's built-in web UI.

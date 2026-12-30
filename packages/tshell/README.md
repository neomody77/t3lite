# TShell (`packages/tshell`)

Reusable Go + Wails v3 + Tailcat multi-app desktop runtime. One binary hosts a built-in Mini-App Launcher (`127.0.0.1:49370`) plus any number of isolated mini-app windows.

## Isolation model

Each mini-app runs inside its own window with five isolation boundaries:

1. **Dedicated loopback origin**: persistent `127.0.0.1:<port>` (`49371` reserved for built-in T3Lite, `49372+` assigned in `apps.json`) separates `localStorage`, `IndexedDB`, and `CacheStorage` while bypassing system HTTP proxies configured for `127.*`.
2. **`HttpOnly` cookie namespacing**: `AppProxy` prefixes upstream `HttpOnly` cookies with `__tshell_<appId>__` on response and strips/filters foreign prefixes on outbound requests.
3. **Per-app secret store**: `<dataDir>/apps/<appId>/secrets.json` (`0700`/`0600` atomic write).
4. **Permission allowlist**: `tailcat`, `secrets`, `shell.openExternal`, `shell.pickFolder`, `shell.openUrl`, `shell.window` are enforced in Go inside `AppBridge`.
5. **Tailcat handle ownership**: each `AppBridge` tracks only its own tunnel handles; closing one mini-app window closes only its tunnels.

## `tshell-app.json` manifest

Web URL entry:

```json
{
  "id": "notes",
  "name": "Notes",
  "description": "Private Markdown notes",
  "entryType": "url",
  "url": "https://notes.example.com",
  "permissions": ["shell.openExternal", "shell.window"]
}
```

Tailcat direct entry (no public domain required):

```json
{
  "id": "media-box",
  "name": "Media Box",
  "entryType": "tailcat",
  "tailcat": {
    "address": "tc...",
    "remotePort": 8080,
    "path": "/"
  },
  "permissions": ["shell.openExternal", "shell.window"]
}
```

Remote manifests imported via `tshell://install?manifest=<url>` or the Launcher UI are always stripped of privileged fields (`builtin`, `pinned`, `legacyT3Bridge`, `port`) and require user review before saving.

## Deep-link routing (`tshell://`)

Incoming `tshell://` URLs resolve in three tiers:

1. **Shell control routes**: `tshell://launcher` focuses the Launcher; `tshell://install?manifest=<url>` opens the manifest import review flow.
2. **Explicit mini-app targeting**: `tshell://app/<appId>[/<subpath>][?<query>][#<fragment>]` (aliases: `tshell://open/<appId>/...` and `tshell://<appId>/...`).
   - Apps with `shell.openUrl` and a registered custom scheme receive `<scheme>://<subpath>?<query>#<fragment>` with the raw query preserved verbatim.
   - Apps with `shell.openUrl` and no custom scheme receive canonical `tshell://app/<appId>/<subpath>?<query>#<fragment>` via `window.__tshell.shell.onOpenUrl`.
   - Zero-SDK apps without `shell.openUrl` navigate directly to the safe relative path `/<subpath>?<query>#<fragment>`.
3. **Unqualified shorthand**: `tshell://<action>?<query>` (e.g. `tshell://tailcat?...` or `tshell://pair?pairingUrl=...`) routes automatically when exactly one installed mini-app matches (apps with `shell.openUrl` plus `tailcat`, `legacyT3Bridge`, or `t3lite`/`t3code` schemes for `tailcat`/`pair`), and opens a Launcher picker when multiple mini-apps match so one-time pairing codes are never delivered to the wrong app. Raw link URLs are never exposed in Launcher state JSON.

## JavaScript SDK

```ts
const shell = window.__tshell;
if (shell?.hasPermission("secrets")) {
  await shell.secrets.setItem("token", "value");
}
```

For legacy T3Lite Web compatibility, `window.__t3NativeMac` is aliased only when `legacyT3Bridge: true` is set on the built-in app entry.

## Build & test

```bash
go -C packages/tshell test -v -race ./...
bash clients/macos/build.sh           # builds dist/T3Lite.app (default-app mode)
bash clients/macos/build.sh --tshell  # builds dist/TShell.app (launcher mode)
```

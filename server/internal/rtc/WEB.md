# Browser Tailcat asset transport

The ordinary build does not register `POST /api/rtc/tailcat`. With `tailcatrtc`, registration still requires an enabled `rtc-web.json` in the host's **base directory**. This does not need the mobile `--tailcat` listener, its identity, or the older `T3LITE_RTC_ASSETS` offer endpoint.

## Isolated loopback test

From `apps/server-go`, set `FORK` to the absolute path of the local directory containing sibling `tailcat` and `tailscale` checkouts. Use a temporary modfile; run Go from this directory so the repository's relative replacement for `../../packages/tailcat` still resolves.

```sh
export GOTOOLCHAIN=go1.27.4 GOPROXY=off
: "${FORK:?set FORK to the absolute fork directory}"
work=$(mktemp -d)
cp go.mod "$work/local.mod"
cp go.sum "$work/local.sum"
go mod edit -modfile="$work/local.mod" \
  -replace="github.com/tailscale/tailcat=$FORK/tailcat" \
  -replace="tailscale.com=$FORK/tailscale"
go test -race -mod=mod -modfile="$work/local.mod" -tags=tailcatrtc,rtcfixture \
  -run '^TestWeb' ./internal/rtc
```

`TestWebLoopback` creates a disposable owner cookie and a loopback TLS DERP server on a random port. It rotates the identity, authenticates both TCP ports, checks the relay gate, and revokes the session without sending an ICE answer. `TestWebBusinessFallback` exercises signed uploads and cancellation in memory; it tests the admission callback, **not** ICE connectivity.

## Optional isolated host

Use a separately running **loopback-only** TLS DERP fixture. Set `DERP_PORT` to that fixture's port and `WEB_ROOT` to the absolute path of the test web build containing the matching WASM files. Reuse the temporary modfile above. Do not use a live host base directory.

```sh
: "${DERP_PORT:?set loopback TLS DERP port}" "${WEB_ROOT:?set test web build}"
mkdir -m 700 "$work/base" "$work/workspace"
printf '{"enabled":true,"derpHost":"127.0.0.1","derpPort":%d,"regionId":901,"stun":"","sharedBytesPerSec":524288}\n' \
  "$DERP_PORT" > "$work/base/rtc-web.json"
go build -modfile="$work/local.mod" -tags=tailcatrtc,rtcfixture -o "$work/fixture-host" ./cmd/t3lite
T3LITE_RTC_ASSETS=0 "$work/fixture-host" server --host 127.0.0.1 --port 0 \
  --base-dir "$work/base" --cwd "$work/workspace" --web-root "$WEB_ROOT"
```

Stop the isolated process before discarding its temporary data. **Never ship `rtcfixture`**: only this tag and the literal `127.0.0.1` together allow the fixture's self-signed certificate and custom DERP port. Normal `tailcatrtc` requires TLS on port 443 and does not set `InsecureForTests`. Use an explicit DERP hostname and an empty `stun` for local candidates, or `stun:hostname:port` for a trusted self-hosted standard UDP Binding responder (1–65535). The pinned derper STUN implementation rejects generic Binding requests; use a separate listener, not the Tailcat socket's mapping. A fixture DERP node permits only empty STUN or `stun:127.0.0.1:port`. Region IDs must be positive JavaScript-safe integers. The browser HTTP fallback uses `sharedBytesPerSec` (32768–1073741824); outgoing DERP data gets a separate per-server cap of one quarter of this value, not a combined ingress/egress quota.

Each bootstrap replaces the previous identity for that cookie. There are four concurrent slots per service; saturation and start throttling return 429 with `Retry-After`. The one-use business and control handshakes share a 45-second deadline. Sessions end after two minutes without business frames, 30 minutes total, earlier cookie expiry, revocation, or shutdown. Never log the returned address or token: the address embeds a temporary PSK.

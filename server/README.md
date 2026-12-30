# t3lite Go server

Go implementation of the existing t3lite HTTP and Effect RPC transport, with Tailcat served by the same handler through an in-process `net.Listener`. The server does not proxy requests to the Node backend. Provider CLIs remain external executables, as in the original server.

Git belongs to the agent's CLI/terminal workflow. The host does not initialize repositories, switch branches, fetch, create Git worktrees, poll VCS status or create/restore Git checkpoints. Ordinary directories, file operations and terminal commands remain available. Existing Git repositories and stored checkpoint history are preserved.

Device Panel, device scanning/control/streaming, managed Chromium and remote browser streaming are outside this host's product scope. Their legacy RPCs retain explicit disabled/unavailable or genuinely empty states. This does not disable agent CLI tools such as `adb`/`xcrun`, ordinary file/image/Markdown previews, terminal WebViews, connection pairing, environment management, access revocation or guest sharing. Device approval in authentication is independent of device-screen control.

Provider-native child tasks appear in the parent timeline. A child card is not a new chat: it only exposes the provider's confirmed public progress and result, not a private transcript. Claude tasks with a live task handle can be stopped individually. A stop receipt means the command was accepted, not that the child has finished. The host never substitutes a parent interrupt or a new turn for an unavailable child action. If an attempt ends without a child result, its unresolved cards are marked interrupted, not successful. Older sessions without child events cannot be reconstructed from a tool name alone.

Protocol fixtures cover specific operations; they do not establish complete App/Web compatibility or visual acceptance.

## Build and run

Build from a checkout containing both this module and `packages/tailcat`. Go 1.27.4 or newer is required by the local Tailcat module.

```sh
go -C apps/server-go build -o /tmp/t3lite-go ./cmd/t3lite
go -C apps/server-go build -trimpath -ldflags='-s -w' \
  -o /tmp/t3lite-go-release ./cmd/t3lite
```

Start with a fresh data directory. Port `0` selects an available loopback port; the JSON listening event reports its URL and environment ID.

```sh
go_host_dir="$(mktemp -d "${TMPDIR:-/tmp}/t3lite-go.XXXXXX")"
/tmp/t3lite-go server --base-dir "$go_host_dir" \
  --host 127.0.0.1 --port 0 --cwd /path/to/workspace --json
```

`--web-root /path/to/existing/web/build` serves the existing web bundle. Without it, the API is available and the root page returns 404. The client-facing origin is configured at runtime; it is not baked into a rebuilt frontend.

New integrated terminals use the host account's login shell in interactive mode. To override it, set `T3CODE_TERMINAL_SHELL` to an executable path in the host service environment. If the account shell is unavailable, the host tries `$SHELL`, `/bin/zsh`, `/bin/bash`, then `/bin/sh`. This does not change how a provider CLI runs its own commands.

For an HTTPS reverse proxy, set the exact public origin clients use:

```sh
/tmp/t3lite-go server --base-dir "$go_host_dir" \
  --host 127.0.0.1 --port 49200 --public-url https://code.example.test --json
```

`--public-url` accepts a single HTTP(S) origin: scheme, hostname and optional port. A trailing `/` is normalized away; userinfo, other paths, query strings, fragments and invalid ports are rejected before startup. The proxy must preserve the request path. This flag selects the primary origin used to verify DPoP proofs, browser cookie origins and HTTPS cookie security; it does not start TLS, configure a proxy or change the TCP bind address. `Forwarded` and `X-Forwarded-*` headers do not select a trusted origin. The JSON listening event keeps the local listener in `url` and adds the configured `publicUrl`.

DPoP also supports two bounded transports without changing key, token-hash, method, path, clock or replay checks:

- The CLI supplies the exact HTTP origin of a concrete bound TCP address as `host.Config.DirectHTTPOrigin`. A proof for this alternate must match the request's actual HTTP authority and exact escaped path. A wildcard bind does not invent an arbitrary direct origin; configure the public URL or an explicit embedding configuration for that deployment.
- Only the in-process Tailcat HTTP listener uses `Server.TailcatHandler()`. Its private request context additionally accepts the actual request's HTTP `127.0.0.1`, `localhost` or `[::1]` origin, including the native gateway's random port. The mobile gateway uses `internal/forward` to splice TCP bytes, so it preserves the original client Host. The signed origin must equal that actual authority, not any other loopback port or remote hostname. Zero ports and malformed authorities are rejected. The normal public handler does not acquire this policy from a loopback peer, Host, `Forwarded`, `X-Forwarded-*` or a client-supplied transport header.

Without `--public-url`, the existing listener URL remains the primary DPoP target. For a local Android emulator connecting through its host alias, use `--public-url http://10.0.2.2:49200` with `--port 49200`. WebSocket ticket and upgrade proofs use the same transport-aware rules. Browser cookie requests continue to accept the actual request's same origin (including `localhost` when that is the request Host), the configured public origin, or an explicitly configured `auth.Config.TrustedOrigins` exception. Those browser exceptions do not add DPoP targets, and different schemes or ports are not same-origin. Guest-share publication remains controlled separately by `--guest-public-url`.

Node derives DPoP's target from each request URL and also honors `X-Forwarded-Proto: https`. Go deliberately keeps the public origin explicit and ignores forwarding headers for proof authority; only the marked Tailcat listener and an explicitly configured exact direct authority add alternate targets. This preserves current native signing behavior without trusting arbitrary forwarded hosts. Offline regressions exercise the original shared `DpopProof.createProof`, the real mobile TCP forwarder with a local-only dial, new pairing exchange, persisted bound-session reads/renewals, ticket issuance and authenticated WebSocket RPC. They do not establish live DERP connectivity or real-device acceptance.

Auth commands use the same `--base-dir` as the server:

```sh
/tmp/t3lite-go auth pairing create --base-dir "$go_host_dir" --ttl 10m
/tmp/t3lite-go auth session list --base-dir "$go_host_dir"
/tmp/t3lite-go auth session revoke SESSION_ID --base-dir "$go_host_dir"
```

Pairing and session issue output contains credentials. Keep that output private. The protocol fixture provisions and revokes its own temporary credentials; use [the compatibility harness](compat/README.md) for isolated testing.

For first-time mobile pairing, add `--tailcat --tailcat-pairing-file "$private_dir/mobile.link" --ttl 5m` to the Go server startup command. Use a new path in a private directory. The server writes one `t3lite://tailcat` link with the listener address and port, environment ID and a fresh standard pairing code to an owner-only file (0600). Existing files cause startup to fail. Transfer the link privately to the phone and delete the file after use. The single-use code expires after `--ttl` (default 5 minutes). The Tailcat address remains secret after expiry.

`--tailcat` additionally starts the in-process Tailcat listener; `--tailcat-port` chooses its service port. It uses the same HTTP/WebSocket handler and persistent identity. Enabling it involves real network activity and is separate from the local compatibility fixtures. Configure `--guest-public-url` or `T3CODE_GUEST_PUBLIC_URL` when guest links need a public origin.

## Inspect live connections (macOS and Linux)

Run either command as the OS user running the host. Use the same `--base-dir` as `server` or `master`.

```sh
/tmp/t3lite-go connections --base-dir "$go_host_dir"
/tmp/t3lite-go connections --base-dir "$go_host_dir" --json
```

Each invocation reads a snapshot from private Unix sockets. The host checks peer credentials, stores live entries in memory and samples paths on demand. There is no HTTP endpoint, periodic polling or connection history. Closed entries disappear. IDs are random per connection and contain no account or device identity.

The `master` process shows native `tailcat_bridge` connections. The `worker` process shows application connections (`ws`, `tailcat_ws`, `rtc_rpc_8890`, `rtc_assets_8888`). One session can appear at both layers, so adding rows or byte counters across layers can double-count it. `standalone` runs without a separate master. During upgrades, workers have independent sockets and may briefly appear together.

`direct` indicates a sampled direct P2P path and `peer_relay` indicates relay use. `negotiating`, `paused` and `disconnected` describe transient state. `unknown` means no recognized route was available. A path sample cannot prove how every packet traveled. Read and written byte counts are cumulative from the server's perspective at the displayed layer.

JSON includes `queriedAt`, `processes` and `unavailable`. Each process reports `role`, `pid`, `sampledAt` and `connections`. Each connection reports `id`, `transport`, `path`, `readBytes`, `writtenBytes` and `startedAt`. Times are UTC. An empty `connections` array is a successful sample with zero tracked entries. A stopped host, an older binary or a failed query can leave a role unavailable. A worker-only upgrade may leave the master unavailable until it is restarted with a supporting binary.

## Client diagnostics (macOS and Linux)

Clients send nothing by default. A manual upload sends one report without enabling future pulls. Keep the originating connection open until the report has been read. The host discards reports on disconnect, session revocation, worker exit or after 15 minutes, whichever comes first.

Run these commands on the host as the account running the service. Use the same base directory as the running host.

```sh
t3lite client-logs list --base-dir "$go_host_dir"
t3lite client-logs pull "$grant_code" --base-dir "$go_host_dir"
t3lite client-logs show "$report_code" --base-dir "$go_host_dir"
```

`list` returns anonymous, single-use `grants` and available `reports` in JSON. Empty collections are omitted. For a manual upload, use its returned code directly with `show`. For a pull, choose a grant from `list`. A `requested` result reserves a report code. Use `show` when the code appears under `reports`. A client can decline by withholding its response. Unanswered requests expire after 30 seconds. No report is created by the pull itself.

The authenticated unary RPC `server.clientDiagnostics` uses `orchestration:read`. Explicit client consent opens one `wait` with no events for up to 15 minutes. Interrupt that request when consent is withdrawn. After `requested`, the client must recheck consent before sending one `respond` on the same connection. `upload` is independent. Neither action can retrieve reports. Only the same OS user can list, request or read them over a private Unix socket scoped to the host directory and environment. There is no web or guest management endpoint.

Each report accepts at most 100 events. The only fields are integer `atMs` relative to the sample window (0–900000), `event` (`connected`, `message`, `steer`, `promote`, `stop`, `sync`, `error`, `disconnected`) and `route` (`ws`, `wss`, `tailcat`, `rtc`, `unknown`). No message text, identifiers, error details, addresses or credentials are accepted. Reports stay in memory. CLI output goes to stdout, so protect any copies you make. The worker caps active grants at 64 and reports at 128. Manual uploads are limited to one per five seconds per connection. Diagnostic calls are limited to 24 per minute per connection and 240 per minute per worker.

## Local control and worker upgrades (macOS and Linux)

`master` is the stable entry point. It holds the base lock, TCP and optional Tailcat listeners, and enforces a single database writer. `reload` replaces the control process and worker together while the master, its configuration and Web assets stay in place. Keep the launcher and releases at distinct immutable paths, including any release still referenced by the base.

**First deployment.** Moving from standalone `server` or a master without the control protocol requires a maintenance window. Let work finish, stop the service, back up the stopped base, then start the new `master` with the same base and listener settings. An old master cannot gain this protocol through `reload`. On a fresh base the launcher supplies both processes. For legacy state the launcher supplies control and the recorded active binary still supplies the worker. That binary must support the worker handshake. Use the first successful `reload` to move both roles to a release that supports both protocols.

```sh
/opt/t3lite/launcher/t3lite master --base-dir "$go_host_dir" \
  --host 127.0.0.1 --port 49181 --cwd /path/to/workspace --json

# From another shell as the same user, with the same absolute base directory:
/opt/t3lite/launcher/t3lite reload --base-dir "$go_host_dir" \
  --worker-binary /opt/t3lite/releases/v2/t3lite --sha256 "$expected_sha256"
/opt/t3lite/launcher/t3lite status --base-dir "$go_host_dir"
```

Use a trusted build's SHA-256. The new control process takes over upgrade orchestration first. It preflights the new worker while the old worker still serves requests. At `waiting-idle`, `controlVersion` can already show the new release while `active` still shows the old one. The controller retries a busy drain. Follow the same `updateId` in `status` until `committed`, `rejected` or `rolled-back`.

The old worker stops before the new worker opens the databases. Compatible turn runners and terminal sessions can survive the handoff, but existing worker WebSockets must reconnect. New connections may queue and in-flight requests may fail. Check the outcome before retrying a mutation.

Matching nonzero storage versions allow a handoff without a snapshot. Otherwise the master takes a SQLite snapshot after the old worker stops. A failed trial before commit returns to the previous version and restores the snapshot if taken. Other files are outside rollback. If interrupted, restart `master` on the same base. Once committed, both control and worker use the recorded release even on cold starts through the original launcher. Recovery preserves writes made after commit.

## State and offline migration

The default directory is `~/.local/share/t3lite-go/host`, separate from the Node installation. The Go orchestration store is `userdata/go-state.sqlite`; authentication uses `userdata/statev2.sqlite`. Settings remain in `userdata/settings.json`. Do not point a test server at the live Node directory.

The importer accepts an explicit offline Node `statev2.sqlite` copy and requires an empty Go orchestration store:

```sh
/tmp/t3lite-go migrate --base-dir /path/to/new-go-host \
  --from-node-db /path/to/offline-copy/statev2.sqlite
```

Use a consistent SQLite backup or a copy taken after the source server has stopped. Copying only a live SQLite main file can omit WAL transactions. The importer opens its source read-only and imports state in one transaction. It retains unsupported records for inspection, rejects unmaterialized legacy transcripts, and retires in-flight work instead of replaying provider requests. It does not import pending side effects or treat migration as permission to resume old model runs.

Database import alone does not migrate all host files. Preserving an existing environment requires an explicit plan for its environment ID, authentication database and signing keys, settings and secret references, attachment storage, Tailcat identity and workspace paths. Never replace the migrated authentication database with the original orchestration database just because both layouts use the filename `statev2.sqlite`. Work on copies, with the original installation retained for rollback.

For a later cutover: stop writes on Node, retain a consistent backup and its binaries/configuration, migrate to a separate destination, verify readback and client flows, then change routing. Rollback restores routing to the retained Node installation. Go writes made after cutover are not automatically merged back into Node; account for them before rollback. No routing switch is part of the build or migration command.

The Go host allocates new timeline item ordinals above the greatest existing local item ordinal, including sparse ordinals imported from Node. Earlier Go builds allocated by array length; on an imported thread, incrementally received messages could consequently sort before its older history even though a full snapshot showed them last.

For an affected thread, stop the host and retain a consistent backup before using the candidate binary's explicit offline repair. It examines only the requested thread, defaults to a dry run, and requires the original consistent Node migration backup with its independently recorded SHA-256 plus original typed Go creation events proving the array-index allocation defect:

```sh
/path/to/t3lite repair-timeline-ordinals --base-dir /path/to/offline-go-host \
  --thread-id THREAD_ID --from-node-db /path/to/original-node-consistent.sqlite \
  --node-source-sha256 ORIGINAL_BACKUP_SHA256
/path/to/t3lite repair-timeline-ordinals --base-dir /path/to/offline-go-host \
  --thread-id THREAD_ID --from-node-db /path/to/original-node-consistent.sqlite \
  --node-source-sha256 ORIGINAL_BACKUP_SHA256 --apply
```

The Node source opens with `mode=ro` and `query_only`, must have no nonempty WAL, and must match its pinned digest before and after the read. Projection table counts must match the Go migration audit; the target's imported prefix must match IDs, ordinals, types and bindings. Older migration audits do not contain a source digest, so the operator must obtain the pin from the original backup evidence. Normal imports do not retain `node.retained.*` copies of their projection rows.

The apply transaction archives the exact old projection body, rebases only the proven appended Go items, and emits ordinary `turn-item.updated` events so existing client caches reposition those same item IDs. Imported ordinals, message bodies, runs, provider bindings, timestamps and original events remain intact. Repeating the repair changes nothing. Startup does not automatically repair or scan other threads; restart with the candidate after the explicit repair.

### Compare a local send log

Copy the log on the client that sent the message: **Settings → Maintenance → Diagnostics → Local send log → Copy JSONL** on web/desktop, or **Settings → About → Diagnostics → Copy send log** on mobile. Paste it unchanged into a private plain-text JSONL file. This is a best-effort local history of the latest 500 events across environments, not 500 messages. It contains identifiers and timestamps, not message bodies or attachments. Use **Clear** on the same device to remove the local log. A different browser profile or origin has separate storage.

From the repo root, use SQLite CLI 3.44+ with a **standalone, offline SQLite backup** (for example, made with SQLite `.backup`) and its matching `environment-id` file. Only use `immutable=1` on a completed backup, never on a running host or a raw copy that needs its WAL. The query filters the log to that environment. No rows can mean that the export came from a different environment.

```sh
sqlite3 -readonly 'file:/path/to/backup/go-state.sqlite?immutable=1' \
  -cmd 'PRAGMA temp_store=MEMORY' \
  -cmd ".parameter set @log \"'/path/to/send log.jsonl'\"" \
  -cmd ".parameter set @environment \"'/path/to/userdata/environment-id'\"" \
  < apps/server-go/compat/send-log.sql
```

The CSV groups stages by thread, message and base command ID. `dispatch_unobserved` means no message dispatch, ack or send receipt was observed. `missing_receipt` means the log has a dispatch but the snapshot lacks its receipt. `client_confirmed_receipt_missing` indicates a client confirmation without a corresponding receipt in this snapshot. `rejected` indicates an explicit refusal on the last observed attempt. Check `stages` and `reasons` for retries and timeouts. `create_receipt` covers bootstrap only. `committed_no_client_ack` means the server committed the command but the export lacks an ack. `committed_reconciled` means the client later found the message in the thread without a direct ack. `committed_ack` confirms acceptance, not provider execution.

`connections` follows the same order as `stages`. Each sample is `phase:generation` or `?` if unavailable. Generation counts connections within one running supervisor, not across app restarts or browser tabs. `last_disconnect_ms` is the most recent observed exit from connected state, not proof that the disconnect caused a failed send. JSONL also includes the phase start time (`since`), attempt number and last connection failure category when known. Raw errors, endpoint URLs and pairing codes are excluded.

`event_at_seq_or_previous` checks for a matching message or turn item at the receipt sequence (fallback to ack) or one event earlier. `projected` checks the current user message. Missing evidence alone cannot establish loss. Check `run_status` for provider run failure and `steer_status` separately. A failed Steer means delivery was unconfirmed even if the run completed.

## Compatibility boundaries

Chat attachments are uploaded to the host for display and retrieval as before. The host resolves each stored asset ID to a local `file:///` URI. Codex, Claude and ACP receive text references and metadata instead of inline bytes or native media blocks. The agent may inspect files on demand using its existing tools and permissions; a URI does not grant access or make the file public. This does not reduce upload size or change historical provider sessions.

Fork creates an independent conversation at a selected run. Side Chat takes the most recent completed run, even while the parent is working, and shows only its own messages. Without a completed run there is no prior turn to inherit. Neither action isolates files: both conversations still use the same workspace. Merge Back passes child conversation text to the parent's next prompt; it does not merge files or start a run.

The portable handoff captures visible conversation text, not tool internals or attachment bytes. The 64 KiB handoff budget limits model context, not the fork's visible timeline. The host selects intact messages, prioritizing the latest exchange and opening question, and records the number omitted. For an ordinary fork at a completed Codex head, the adapter can use `thread/fork` with `lastTurnId` after verifying the returned history boundary. Other cases start a separate provider session with the captured text, never by resuming the parent.

Steer targets the current provider turn through [Codex App Server](https://developers.openai.com/codex/app-server/), [Claude streaming input](https://code.claude.com/docs/en/agent-sdk/streaming-vs-single-mode), or [Antigravity ACP](https://antigravity.google/docs/ide/extensions/acp/). For Antigravity the host enables text steering only when ACP reports version 1.5.0 or later. Older or unknown versions and follow-ups with attachments use Queue. Only an explicit Restart requests an interrupt and a new attempt on the same Codex run.

Some providers confirm delivery only at the end of the turn. While a steer is pending, ordinary follow-ups queue separately. If delivery is unconfirmed, check the conversation before resending: the host does not automatically retry the message or turn it into a queued task.

The transport follows orchestration protocol 2 and Effect v4 JSON RPC framing, including stream acknowledgements, interruption and request-level defects. Payload metadata is generated from all 257 original RPC declarations; this count is not a count of fully implemented features. See [payload validation limitations](internal/validation/README.md) and [fixture coverage](compat/README.md).

The compatibility target is the currently trimmed t3lite backend. Its deliberately disabled peripheral features retain their refusal/empty-stream behavior where implemented. Host-managed Git operations are additionally disabled by the product boundary above: old callers receive a schema-compatible refusal instead of a fabricated successful Git result. A known RPC without an implementation reports a request defect rather than fabricating a success or a business error outside that method's schema.

Remaining acceptance work includes real provider execution, the installed App/Web flows and visual checks, real Tailcat/DERP connectivity, and migration of a representative offline host copy. Current implementation limits include full-projection thread snapshots without historical pagination/budgeting, incomplete tool-specific rendering records, partial native-session history formats, and terminal history across restarts. Managed/desktop operations without an available Go hook return an explicit unavailable error. These gaps must be assessed before replacing an existing host.

## Verification and licensing

```sh
go -C apps/server-go test -race ./... -count=1 -timeout=180s
go -C apps/server-go vet ./...
```

The TypeScript harness uses the original contracts and Effect client against a separately owned isolated instance. It uses a scripted provider executable and makes no model inference request. Keep evidence and binary artifacts outside the source checkout. Record the binary hash alongside each report so earlier fixture results cannot be mistaken for verification of a later build.

Source licensing follows the repository [LICENSE](../../LICENSE) and [trademark policy](../../TRADEMARK.md). Distributions must preserve applicable third-party license/NOTICE texts, including dependencies brought in by Tailcat and SQLite. A stripped binary retains the same licensing obligations.

# Go protocol compatibility fixture

This harness sends real HTTP and WebSocket requests to a separately started, fresh Go server. It uses the installed Node server's `effect` version, the actual `WsRpcGroup`, `RpcClient`, `RpcSerialization.layerJson`, and `Schema.toCodecJson`. It does not reimplement response schemas or run an LLM.

Run from the owning Node package with Node 26 and the existing dependencies:

```sh
cd apps/server
node ../server-go/compat/run.mjs --catalog --self-test
node ../server-go/compat/generate-defaults.mjs --check
node ../server-go/compat/generate-rpc-metadata.mjs --check
```

The catalog writes the complete static settings defaults, mandatory decoded fields, all 257 RPC declarations, and schema-validated request fixtures to a new run directory. The decoder self-test deliberately omits required projection/terminal/shell/command fields and requires rejection. These checks only verify the harness; they are not server compatibility evidence.

To regenerate the Go-embedded files after the TypeScript contracts change:

```sh
node ../server-go/compat/generate-defaults.mjs
node ../server-go/compat/generate-rpc-metadata.mjs
```

`internal/compat.DefaultServerSettings()` returns a fresh map; `DefaultServerSettingsJSON()` returns a byte copy. `RPCScopes()` returns the exact static `RPC_REQUIRED_SCOPES` table; `RPCMethods()` returns each method's `Kind` and `Stream`. Payload-dependent authorization remains the server's responsibility. The generators import compile-time module exports only, without building services or reading user configuration.

The orchestration shell schema requires a positive integer `schemaVersion`: both 1 and 2 decode successfully, while 0 fails. This differs from the orchestration transport protocol, which must be version 2 in the HTTP header and WebSocket URL.

After the implementation owner starts a fresh, test-only Go instance on a loopback port:

```sh
node ../server-go/compat/run.mjs --url http://127.0.0.1:PORT --isolated
```

The separate launcher can provision the entire isolated fixture from an already-built CLI. It creates a new host directory, mints its own short-lived pairing credential, binds an ephemeral loopback port, runs the harness and terminates only the server process it spawned. It never enables Tailcat:

```sh
node ../server-go/compat/run-isolated.mjs --binary /absolute/external/path/to/t3lite
```

Set `COMPAT_BOOTSTRAP_TOKEN` or `COMPAT_BEARER_TOKEN` in the environment when that instance requires authentication. The harness uses browser-session bootstrap, session-cookie HTTP requests and freshly minted WebSocket tickets. It does not persist credentials in fixtures or evidence. Never target a running user instance. `--isolated` is an explicit assertion by the caller that the target and its data belong to this test. Only loopback URLs are accepted.

The fixture workspace is newly allocated under the external evidence directory. The suite registers a `mock` instance using the real Codex subprocess driver pointed at the executable `compat/mock-codex.mjs`. It then exercises first-user config/shell, project creation, thread creation, settings and model updates, Unicode file write/read/metadata, a real PTY command and resize, deterministic streamed provider completion, and reconnect with replay of a mutation committed while the client was offline. The mock executable implements the external JSON-RPC process boundary; it is not an alternate Go backend and never calls a model service.

Use `--through connect` (or `provider`, `project`, `thread`, `settings`, `model`, `files`, `pty`, `message`) to diagnose a partial implementation. Later cases remain `UNVERIFIED`, and an otherwise successful subset is reported as `PARTIAL`. Assertions await actual stream events; there are no sleeps or polling loops. The default 60-second transport deadline prevents a broken stream from hanging indefinitely; `--deadline '20 seconds'` shortens it for an immediate local fixture. `--allow-existing` permits another run on the same isolated instance after a partial run, explicitly recording that the empty first-user assertion was not rerun. Keep the original fresh-instance evidence for that assertion. `--auth-file /external/fixture-auth.json` can read a test-only CLI-issued pairing or bearer document without placing its contents in command arguments.

Config subscriptions may publish either a full `snapshot` or `settingsUpdated` after a settings patch. The settings test accepts both, while requiring a newly generated option marker so a queued older event cannot satisfy it.

Each invocation prints its `report.json` path. It records individual cases, actual scrubbed HTTP bodies and RPC frames, and which original contract decoded each observed response/event. The default destination is the task's external scratch `work/t3lite-go-rewrite/compat` directory. Override it with `--evidence /absolute/external/path` or `T3_COMPAT_EVIDENCE`; evidence inside the source checkout is rejected. Test workspaces remain there for inspection. The harness never starts or stops servers.

Payload validation is a separate implementation boundary. `generate-rpc-payloads.mjs` emits all 257 standalone Draft 2020-12 payload schemas, source-derived semantic helper schemas and a method-specific approximation audit. `internal/validation.New()` compiles them once, and `Validate(method, payload)` checks the raw JSON shape plus the explicitly implemented runtime filters. See `PAYLOAD_AUTHORIZATION.md` for decoded-field scope conditions and `internal/validation/README.md` for coverage and remaining decoder differences. Regenerate/check locally with:

```sh
node ../server-go/compat/generate-rpc-payloads.mjs --check
node ../server-go/compat/generate-validation-fixtures.mjs --check
node ../server-go/compat/check-rpc-payloads.mjs
```

UI review is `NOT_APPLICABLE` for this protocol-only scope. Passing these tests does not establish web/mobile/desktop visual or interaction acceptance, other provider correctness, production data migration, Tailcat runtime behavior, or compatibility of every peripheral RPC.

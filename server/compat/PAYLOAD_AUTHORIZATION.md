# Payload shape and conditional authorization

`rpc-payload-schemas.json` is generated from every actual `WsRpcGroup` payload schema through the canonical JSON codec. It is an input-shape boundary, not a permission table or a decoder. `rpc-scopes.json` remains the exact static table. Neither table replaces the payload-dependent logic in `apps/server/src/auth/RpcAuthorization.ts`.

The original middleware receives an already decoded payload. JSON Schema leaves unknown properties open under Effect's default `onExcessProperty: "ignore"`, but does not strip them or apply field defaults/aliases. Base scope decisions on recognized, correctly decoded fields. In particular, do not count an ignored unknown patch key as a settings change, or confuse an optional field's wire `null` with a decoded, supplied value. A malformed payload is a request-schema error/defect, not evidence that the caller lacks authorization.

`requiredScopesForServerSettingsPatch` computes a union, replacing the default static `settings:write` requirement when only a different category changes:

| Decoded change | Required scope(s) |
| --- | --- |
| Ordinary setting keys, or an empty patch | `settings:write` |
| `providers`, `providerInstances`, `usageLimitSources`, `textGenerators`, `secretProviders` | `providers:manage` |
| `requireConnectDeviceApproval`, `enablePreviewTunnel` | `access:write` |
| A valid `SecretReference` anywhere in the patch | Add `providers:manage` |
| Removing a secret provider with a `null` entry | Add `settings:write`, as well as `providers:manage` |
| `defaultProjectScripts` supplied, any non-null `projectScriptOverrides` entry, or nested `projectSettingsOverrides[*].defaultProjectScripts` supplied | Add `orchestration:operate` |

Undefined fields are ignored. An empty script array still counts as supplied; deleting an individual script override with `null` does not itself add script execution authority. `containsSecretReference` recursively checks the actual `SecretReference` schema (`provider` and `reference` with their validators), not a substring or the presence of a field named `secret`.

`server.updateSettings` also accepts `providerInstanceMutation`: if it is the only effective change, require only `providers:manage`. If a recognized patch change accompanies it, union the patch-derived scopes with `providers:manage`. Do not retain the static `settings:write` requirement unconditionally.

`requiredScopesForProjectMutation` always requires `orchestration:operate`. A delete, or a create/update with no supplied `scripts`, needs only that scope. Supplied scripts—including `[]`—also use the settings patch helper with `defaultProjectScripts`, resulting in `settings:write` as well. Unknown keys on a delete are not supplied decoded scripts.

`assets.createUrl` selects one resource-dependent read scope, rather than blindly adding the static default:

| Validated resource | Scope |
| --- | --- |
| `workspace-file`, `media-file`, `draft-workspace-file` | `filesystem:read` |
| `native-app-icon` whose `app._tag` is `app-path` | `filesystem:read` |
| Other supported asset variants/native app references | `orchestration:read` |

For all these cases, validate the resource discriminator and its full payload first. A malformed or unknown resource must not fall through to a permission fallback.

The original RPC middleware contains more conditional rules beyond these three helpers, including provider sign-out prompts, resource telemetry retry, secret-reference operations, source-control actions and pairing/link access. The exact source remains `RpcAuthorization.ts` and `packages/contracts/src/clientRpcPermissions.ts`; do not replace those branches with method-name prefixes.

Generation/check commands from `apps/server`:

```sh
node ../server-go/compat/generate-rpc-payloads.mjs --check
node ../server-go/compat/generate-rpc-metadata.mjs --check
node ../server-go/compat/check-rpc-payloads.mjs
```

The latter checks representative structural acceptance, confirms six JSON-Schema-versus-original-decoder gaps, and exercises the actual settings/project scope helpers without building services or contacting a server. The Go validator and its runtime semantic checks are documented in `internal/validation/README.md`.

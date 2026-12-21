# RPC payload validation boundary

`validation.New()` compiles all 257 source-derived Draft 2020-12 schemas and the helper schemas once. `Validate(method, payload)` reuses those compiled schemas, rejects undeclared methods, applies the semantic filters below and leaves the caller's payload unchanged. The loader accepts embedded schemas only; compilation does not fetch schema URLs.

```go
validator, err := validation.New()
if err != nil {
    return err
}
// After receiving a JSON RPC request, before dispatching it:
if err := validator.Validate(method, payload); err != nil {
    // Map to the transport's request-schema defect/error handling.
    // Do not turn this into EnvironmentAuthorizationError or a declared RPC Fail.
    return err
}
```

Failures are `*validation.Error` with `Method`, `Path`, `Rule` and an unwrap-able `Cause`. Its message does not include rejected values; `Cause` is excluded from JSON encoding. The host owns the Effect transport mapping. This package does not invent an authorization failure or add a new public RPC error contract.

The embedded shapes come from `WsRpcGroup.requests[*].payloadSchema`, `Schema.toCodecJson` and `Schema.toJsonSchemaDocument`. Their local `$defs` remain inside each standalone schema. The generated `rpc-payload-audit.json` identifies transformations, custom filters and approximated constraints per method. Intentionally unrestricted `Unknown`, `Any` and built-in `Schema.Json` values are recorded; a new opaque declaration without a structural codec fails generation by exact method instead of becoming `{}`.

These eight methods have additional runtime checks sourced from the original contracts:

| Method | Additional checks |
| --- | --- |
| `server.updateSettings` | Speech terms/aliases must be nonempty and unique after JavaScript whitespace trimming, NFC and lowercase. Apply to project overrides too. Host IDs must be unique within each host list; `local` is reserved. EAS idle time must be less than session time, including source defaults 10/30. |
| `orchestration.getTurnDiff` | `fromTurnCount <= toTurnCount`. |
| `preview.open`, `preview.resize` | Freeform/preset area must be at most `3840 * 2160`. |
| `scheduledTasks.upsert` | Webhook replay/coalesce templates need a valid body/headers/query/request placeholder and no unmatched double braces. |
| `assets.persistChatAttachments` | Accessibility trees have at most 10,000 total nodes and at most 32,000 serialized UTF-16 units. Unknown fields are stripped and accessibility strings trimmed before the size check. |
| `orchestration.launchThread` | Apply attachment/accessibility and context checks to the initial message. |
| `orchestration.dispatchCommand` | Apply the same checks to the exact message/create/edit/response fields; enforce context raw serialized limit, uniqueness after dropping malformed context records, a supplied recovery toggle, and full shape for known notification kinds. |

Helper schemas and known discriminator lists are generated from the source contracts too. Context records are inspected with generated known/unknown record schemas; known terminal/review ranges and accessibility validity affect whether a record survives. The checks do not reject an entire message merely because one forward-compatible record is malformed.

The package is **not a full Effect decoder**. Remaining differences include:

- It does not return normalized values, apply all defaults, trim all strings, remove all unknown keys, translate legacy aliases, parse DateTime/Duration values or run every custom codec. A `ModelSelection` source object can satisfy the generated raw shape while its custom decoder rejects the values.
- JSON Schema string limits count code points. Effect's ordinary string length checks count UTF-16 units; supplemental UTF-16 counting here is limited to the explicit runtime checks above. Regex flags and omitted/approximated patterns listed in the audit need separate runtime handling.
- Speech lowercase uses Unicode default-locale casing. JavaScript `toLocaleLowerCase()` follows the Node host's default locale; a locale such as Turkish can differ. The current source fixtures verify the tested whitespace/case/NFC cases, not every locale.
- Context candidate checking uses generated raw/decoded shapes plus the listed filters. The candidate-only string projection is not a general implementation of every composer-context transformation.
- Serialized-length checks model JavaScript string escaping/UTF-16 counting on parsed JSON values. Go's handling of lone surrogate code units and very large numeric values is not identical to JavaScript's.
- Authorization, mutable resource state and provider-specific validation remain outside this package. Guards must use the correctly decoded/recognized fields rather than treating JSON Schema acceptance as normalization.

`go test -race ./internal/validation ./internal/compat` compiles the complete schema inventory and compares 48 local fixtures against acceptance evaluated by the original TS Effect decoder. Fixtures include matching positive cases and counterexamples for all eight methods, and verify that the input was not mutated. The generators live in `apps/server-go/compat` and run from `apps/server` with Node 26:

```sh
node ../server-go/compat/generate-rpc-payloads.mjs --check
node ../server-go/compat/generate-validation-fixtures.mjs --check
node ../server-go/compat/check-rpc-payloads.mjs
```

These tests use local schemas/data only. They neither start a server nor replace the prior 11-stage HTTP/RPC evidence. UI applicability is `NOT_APPLICABLE`: this is protocol validation with no rendered UI inspected.

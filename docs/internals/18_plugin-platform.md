# 18 · Plugin Platform (`Host API v1` Proposal)

Status: **Phase 1 & 2 implemented** (Phase 3 planned).

## Goal & Core Stability Principle

T3Lite plugins (`wiki`, `cron`, `usage`, and future extensions) must build on a **small, orthogonal, versioned core API (`Host API v1`, `core.*`)** instead of adding plugin-specific host RPCs (such as `host.getUsageSummary` or `host.refreshUsageRates`) to `server/internal/host` every time a new plugin ships.

- **Core owns**: authentication, capability enforcement, process isolation, hot-reload, transparent MCP proxying, audit logging, and raw primitive host capabilities.
- **Plugins own**: domain logic, aggregation, scheduling, pricing overrides, search indexing, and UI rendering.

## Capability-Based Permissions (`plugin.json`)

Each plugin declares the exact host capabilities it needs:

```json
{
  "id": "usage",
  "name": "Usage",
  "version": "1.0.0",
  "capabilities": ["workspace.read", "telemetry.read", "storage.kv", "ui.contribute"]
}
```

Enforcement rules:
- **Default deny**: Calling any `core.*` method outside a plugin's declared `capabilities` returns `403 Forbidden`.
- **Authenticated identity**: Requests to `/internal/plugin/v1/call` are authenticated with per-plugin HMAC tokens derived from the host secret, preventing one plugin from impersonating another.
- **Unified auditing**: Every `host`, `rpc`, `mcp`, `schedule`, `admin`, and `lifecycle` call is recorded in `userdata/logs/plugin-audit.jsonl` (10 MiB rotation, secret redaction, bounded payloads).

## Core Capability Namespaces (`Host API v1`)

Eight standardized namespaces cover current and foreseeable plugin use cases:

| Capability | Methods / Contract | Primary Consumers |
| --- | --- | --- |
| `workspace.read` | `core.workspace.listProjects`, `core.workspace.listProviders({ includeLimits?, refreshLimits? })`, `core.workspace.getEnvironment` | `cron`, `usage`, dashboards, automations |
| `threads.read` | `core.threads.list`, `core.threads.get` | `cron`, summaries, notifications |
| `threads.write` | `core.threads.create` (optional `initialPrompt`), `core.threads.sendMessage`, `core.threads.stop` | `cron`, webhook/bot triggers, workflows |
| `telemetry.read` | `core.telemetry.queryUsageRecords`, `core.telemetry.getPricingCatalog` (raw normalized usage records + baseline rates; plugins compute rollups/buckets/cost) | `board` (built-in Usage), budget alerts, billing exports |
| `storage.kv` | Plugin-scoped atomic KV store under `userdata/plugins/<pluginId>/` (`get`, `set`, `delete`, `list`) | `cron`, stateful plugins |
| `plugins.call` | `core.plugins.list`, `core.plugins.call({ pluginId, method, params })` (self-call & cycle guarded, 30s timeout, audited as `actorType: "plugin"`) | `board`, workflow/automation compositions |
| `events.subscribe` | Core lifecycle events (`thread.completed`, `thread.failed`, `run.finished`, `project.changed`, `provider.statusChanged`, `settings.changed`) via stdio notification or cursor pull | automations, notifications, live dashboards |
| `ui.contribute` | Declarative `plugin.json` extension points: `sidebarPages` (live), plus planned `composerMentions` (replacing hardcoded wiki `@` search), `threadActions`, `settingsSections` | `wiki`, `usage`, `cron`, future UI extensions |

### Why Raw Primitives Matter

Instead of exposing `host.getUsageSummary` (which couples server code to period buckets, chart layout, and override logic), `core.telemetry.queryUsageRecords` returns normalized usage events and `core.telemetry.getPricingCatalog` returns baseline model pricing. `plugins/board` (which now includes the built-in Usage dashboard & live widgets), a future budget-alert plugin, or a billing exporter can all compute their own metrics without touching `server/internal/host`.

## Isolation & Operations Contract

- Each plugin runtime executes in its own process group (`Setpgid: true`) with bounded stderr tail capture (4 KiB).
- Plugin crashes never bring down the main Go host or sibling plugins.
- A file-fingerprint watcher hot-reloads modified plugins automatically (2s interval).
- MCP servers declared by plugins are wrapped through `--internal-plugin-mcp-proxy` so every tool call is transparently audited.

## Migration Roadmap (Zero Breakage)

Legacy `host.*` methods remain as deprecated aliases until all bundled plugins migrate:

1. **Phase 1 — Capability Gate & Core Primitives**:
   - Parse and enforce `capabilities` in `plugin.json` (with compatibility allowlist for existing `host.*` aliases).
   - Add `core.workspace.*`, `core.threads.*`, `core.telemetry.*`, and `core.storage.*` endpoints in `server/internal/host`.
2. **Phase 2 — Migrate Bundled Plugins**:
   - Move `plugins/cron` onto `core.workspace.*`, `core.threads.*`, and `core.storage.*`.
   - Move `plugins/usage` onto `core.workspace.listProviders({ includeLimits, refreshLimits })`, `core.telemetry.*`, and `core.storage.*`, shifting usage bucketing and cost aggregation out of the Go host into `plugins/usage`.
   - Remove deprecated `host.*` aliases after verifying zero callers remain.
3. **Phase 3 — Events & Declarative UI Contributions**:
   - Implement `events.subscribe` (stdio push + cursor pull).
   - Add declarative `contributes.composerMentions`, `contributes.threadActions`, and `contributes.settingsSections`, decoupling wiki `@` mentions from Web and Mobile client cores.

## API Governance Rule

Any proposal to add a new `core.*` method must satisfy all four criteria:
1. Serves **at least two distinct plugin use cases** (not a single plugin's UI/business helper).
2. Maps cleanly to a **scoped capability** in `plugin.json`.
3. Includes **contract tests** covering auth/capability denial, audit emission, and error handling.
4. Follows **additive-only evolution** within `Host API v1` (breaking changes require `v2`).

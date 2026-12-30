---
name: t3lite-cron
description: Manage local scheduled script and agent jobs via the Crontab CLI.
---

# T3Lite Crontab CLI

Invoke: `node "${T3LITE_PLUGIN_DIR_CRON:-$HOME/.local/share/t3lite/plugins/cron}/cli.mjs" <command>`

## Commands

- List jobs (always inspect first to avoid duplicates):
  `list`
- Preview a cron expression before saving unfamiliar schedules:
  `preview "0 9 * * *" [--tz Asia/Shanghai] [--count 5]`
- Create or update a job:
  `upsert --json '{"name":"...","kind":"script","schedule":"@every 5m","enabled":true,"script":{"command":"..."}}'`
  or `kind: "agent"` with `"agent": {"prompt":"...","projectId":"...","runtimeMode":"full-access","threadMode":"new"}`.
- Inspect, toggle, run, delete:
  `get <jobId>` | `enable <jobId>` | `disable <jobId>` | `run-now <jobId>` | `delete <jobId> [--delete-runs]`
- Inspect execution logs:
  `runs [--job-id <id>] [--limit 20]` | `read-run <runId> [--job-id <id>]`

For Workspace dashboard auto-updates, prefer `kind: "script"` invoking `node ~/.local/share/t3lite/plugins/wiki/cli.mjs push <boardId> <widgetId> ...` (zero LLM cost).

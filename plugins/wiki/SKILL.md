---
name: t3lite-workspace
description: Manage Notion-like Workspace Markdown pages, inline SQLite images, live SQLite-backed widgets (metrics, timeseries, tables, status, Kanban), and Usage/quotas via CLI.
---

# T3Lite Workspace CLI

Invoke: `node "${T3LITE_PLUGIN_DIR_WIKI:-$HOME/.local/share/t3lite/plugins/wiki}/cli.mjs" <command>`

Important: **Never render charts/metrics to PNG/SVG files on disk.** Push structured data into SQLite via `push` and embed a `t3-widget` block in Markdown so the UI renders it live.

## Markdown pages & `t3-wiki://` links
- `page list [--space global]` | `page search "<query>"`
- `page read <path>` | `page delete <path>` | `page rename <from> <to>`
- `page write <path> --title "<Title>" --tags a,b --stdin` (or `--content "..."`)
- `page append <path> --stdin`
- Cite pages back to the user as `[Title](t3-wiki://global/<encodedPath>)`.

## Live SQLite-backed widgets (embed inside any Markdown page)
Embed in Markdown:
````markdown
```t3-widget
{"boardId":"system-temperature","widgetId":"tower-temps"}
```
````
Push/update structured data (auto-creates board + widget + `boards/<boardId>.md` page if missing):
- `list` | `get <boardId>` | `widget-get <boardId> <widgetId>`
- `push <boardId> <widgetId> --type metric --title "CPU" --value 48.2 --unit "°C" --status ok`
- `push <boardId> <widgetId> --type timeseries --title "Temps" --series CPU --value 52.1 --unit "°C"`
- `push <boardId> <widgetId> --type table --json '{"columns":["Name","Val"],"rows":[["a",1]]}'`
- `push <boardId> <widgetId> --type status --json '{"items":[{"id":"api","name":"API","status":"ok","detail":"200ms"}]}'`
- `card-upsert <boardId> <widgetId> --title "Task" [--column todo|in-progress|done] [--priority high]`
- `card-move <boardId> <widgetId> <cardId> <columnId>` | `card-delete <boardId> <widgetId> <cardId>`

## Images & File Attachments (stored in SQLite BLOBs, <= 10 MB, SHA-256 deduplicated)
- `asset add /path/to/file [--mime <mime>]` → returns `{ asset, markdown }`:
  - Raster images (`png/jpg/webp/gif`) → `t3-asset://img-...`, embed as `![alt](t3-asset://img-...)`.
  - Any other file (`pdf`, `zip`, `docx`, `csv`, code, etc.) → `t3-asset://file-...`, embed as `[filename](t3-asset://file-...)`.
- `asset list` → lists stored asset metadata (no BLOB payloads).
- `asset export <idOrUrl> <destPath>` → writes raw bytes from SQLite to `<destPath>`.

## Dashboard & Live Overview Cards
The Dashboard slot starts empty (`active: false`) until explicitly set. Do not create a default dashboard page unless the user asks.
When asked to build or update the Dashboard:
1. Write a Workspace Markdown board (`page write boards/<name>.md --title "<Title>" --stdin`) embedding any requested `t3-widget` blocks (`working-sessions`, `github-prs`, `github-issues`, `github-notifications`, or SQLite `{"boardId":"...","widgetId":"..."}` charts/metrics/tables/Kanban).
2. Pin it to the Dashboard slot via `dashboard set boards/<name>.md`.

Commands:
- `dashboard get` — inspect the active Dashboard page ref (`active: false` when empty)
- `dashboard set <path> [--space global]` — pin a Workspace page/board into the Dashboard slot
- `dashboard clear` — unpin the current board back to the empty Dashboard placeholder

Available live overview `t3-widget` blocks:
- `{"type":"working-sessions","title":"Working Sessions","filter":"active"}`
- `{"type":"github-prs","title":"Pull Requests","state":"open"}`
- `{"type":"github-issues","title":"Open Issues","state":"open"}`
- `{"type":"github-notifications","title":"GitHub Notifications"}`

## Usage & provider quotas
- `usage overview [--period 24h|7d|30d|90d]` | `usage limits` | `usage refresh-rates`

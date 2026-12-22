# T3Lite

Lightweight standalone workspace for T3Lite: a Go orchestration server with Tailcat networking, MCP subagent orchestration, local plugins, a React/Vite web UI, a thin macOS WKWebView shell, and an Expo mobile app.

Derived from [`pingdotgg/t3code`](https://github.com/pingdotgg/t3code) (MIT License).

## Directory Structure

```text
t3lite/
├── server/                     # Go backend (Tailcat, MCP orchestrator, subagents, plugin host)
├── clients/
│   ├── web/                    # React / Vite web client
│   ├── macos/                  # Thin Swift WKWebView + Go Tailcat helper macOS app
│   └── mobile/                 # Expo React Native iOS / Android client
├── plugins/
│   ├── board/                  # Composable dashboards & Kanban plugin (UI + MCP + CLI + runtime)
│   ├── wiki/                   # Local Markdown Wiki plugin (UI + MCP + core)
│   ├── cron/                   # Crontab scheduler plugin (UI + MCP + runtime)
│   └── usage/                  # Usage & provider quotas plugin (UI + MCP + runtime)
├── packages/
│   ├── client-runtime/         # Shared state, multi-route & multi-Tailcat failover
│   ├── contracts/              # Shared Effect Schema / RPC wire contracts
│   ├── shared/                 # Common utilities
│   ├── tailcat/                # Shared Go Tailcat module (server & macOS helper)
│   ├── effect-acp/             # ACP protocol utilities
│   ├── issue-tracker-linear/   # Linear issue tracker integration
│   ├── providers/              # Provider definitions and adapters
│   ├── secret-providers/       # Secret provider definitions
│   └── source-control/         # Source-control definitions and adapters
├── assets/t3lite/              # T3Lite brand icons and assets
├── scripts/                    # Build, branding, mobile update, and security scripts
├── tools/oxlint-plugin/        # Custom lint rules
├── docs/                       # Documentation and operations guides
└── .githooks/                  # Git hooks (pre-push secret/leak scanner)
```

## Requirements

- Node.js `26.13.1` & `pnpm@12.14.0`
- Go `1.27.4`
- macOS with Xcode Command Line Tools (for `clients/macos`)

## Common Commands

```sh
# Install JS workspace dependencies and configure git hooks
pnpm install

# Build
pnpm run build:server
pnpm run build:web
pnpm run build:macos            # builds clients/macos/dist/T3Lite.app (unsigned fallback if no Developer ID)

# Test
pnpm run test:server
pnpm run test:macos-helper
pnpm run test:tailcat
pnpm run test:runtime
pnpm run test:web
pnpm run test:mobile
pnpm run test:wiki
pnpm run test:security

# Typecheck & Lint
pnpm run typecheck
pnpm run lint
```

## Pre-Push Security Check

Every push is checked by [`.githooks/pre-push`](.githooks/pre-push), which runs [`scripts/pre-push-security-check.mjs`](scripts/pre-push-security-check.mjs) to block accidental commits of:

- `.env` files, private keys, certificates, SQLite databases, and `rtc-web.json`
- Tailcat capability tokens, Tailscale/GitHub/AWS/AI/SaaS API keys, JWTs, and hardcoded bearer tokens
- Hardcoded local user home paths (`/Users/<name>/`, `/home/<name>/`)
- Accidental build artifacts or oversized binaries
- Optional machine-local patterns listed in gitignored `.githooks/local-deny-patterns.txt`

Activate manually if needed:

```sh
git config core.hooksPath .githooks
pnpm run security:check
```

## License

MIT + NO CLAUDE License (MITNC-1.0) (`LicenseRef-MITNC-1.0`) — see [`LICENSE`](LICENSE). Portions derived from [`pingdotgg/t3code`](https://github.com/pingdotgg/t3code), copyright T3 Tools Inc. (originally licensed under the MIT License).

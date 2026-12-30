---
name: t3lite-github
description: Add or clone GitHub repositories via SSH or gh, and list, inspect, create, comment, review, merge, and manage Pull Requests and Issues via the local gh CLI.
---

# T3Lite GitHub CLI

Invoke: `node "${T3LITE_PLUGIN_DIR_GITHUB:-$HOME/.local/share/t3lite/plugins/github}/cli.mjs" <command>`

If `--repo` is omitted, the CLI auto-detects `owner/repo` from the current directory's `origin` git remote. Output is JSON on stdout; errors go to stderr with exit code 1.

## Status & Repositories
- `status` — verify `gh` install, auth account, default clone directory, and discovered repos
- `repos [--remote]` — list connected project repos, cloned/saved repos, `defaultRepos`, and optionally `gh repo list`
- `repo list [--remote]` — alias for `repos`

## Add / Clone Repositories (SSH & gh)
- `repo add git@github.com:owner/repo.git --ssh [--dest <dir>] [--title <name>]` — clone via SSH (`git clone`), persist in GitHub plugin, and auto-register as a T3Lite project
- `repo add owner/repo --gh [--dest <dir>] [--title <name>]` — clone via `gh repo clone`, persist in GitHub plugin, and auto-register as a T3Lite project
- `repo add owner/repo --no-clone` — track the repository in the GitHub plugin without cloning locally
- `repo add <target> --no-project` — clone locally without registering as a T3Lite project
- `repo remove <owner/repo-or-url>` — remove a saved/cloned entry from the GitHub plugin (leaves local files untouched)

## Pull Requests
- `pr list [--repo <owner/repo>] [--state open|closed|merged|all] [--search <q>] [--author <a>] [--limit <n>]`
- `pr view <number> [--repo <owner/repo>]`
- `pr diff <number> [--repo <owner/repo>]`
- `pr checks <number> [--repo <owner/repo>]`
- `pr create [--repo <owner/repo>] --title "<title>" [--body "<body>"|--stdin] [--head <branch>] [--base <branch>] [--draft] [--label a,b]`
- `pr comment <number> [--repo <owner/repo>] (--body "<body>"|--stdin)`
- `pr review <number> [--repo <owner/repo>] --event approve|comment|request-changes [--body "<body>"|--stdin]`
- `pr merge <number> [--repo <owner/repo>] [--method squash|merge|rebase] [--delete-branch]`
- `pr close <number> [--repo <owner/repo>]` | `pr reopen <number> [--repo <owner/repo>]` | `pr checkout <number> [--repo <owner/repo>]`

## Issues
- `issue list [--repo <owner/repo>] [--state open|closed|all] [--search <q>] [--label <l>] [--assignee <a>] [--limit <n>]`
- `issue view <number> [--repo <owner/repo>]`
- `issue create [--repo <owner/repo>] --title "<title>" [--body "<body>"|--stdin] [--label a,b] [--assignee u1,u2]`
- `issue comment <number> [--repo <owner/repo>] (--body "<body>"|--stdin)`
- `issue close <number> [--repo <owner/repo>] [--reason completed|"not planned"]` | `issue reopen <number> [--repo <owner/repo>]`
- `issue labels <number> [--repo <owner/repo>] [--add a,b] [--remove c,d]`

## Notifications
- `notifications list [--repo <owner/repo>] [--all] [--participating] [--limit <n>]`
- `notifications read (<threadId> | --all) [--repo <owner/repo>]`

# Git Hooks

## Pre-Push Security & Leak Check

The [`pre-push`](./pre-push) hook runs [`scripts/pre-push-security-check.mjs`](../scripts/pre-push-security-check.mjs) on every `git push` to block accidental leaks before commits leave your machine.

### Activation

`pnpm install` runs `git config core.hooksPath .githooks` automatically. To enable it manually:

```sh
git config core.hooksPath .githooks
```

### Manual Scans

```sh
pnpm run security:check         # scan all tracked files
pnpm run security:check:staged  # scan staged files
pnpm run test:security          # run scanner unit tests
```

### Synthetic Test Fixtures

For verified synthetic negative test vectors (never real secrets), add an inline comment containing:

```text
security-check: allow
```

### Local Private Deny Patterns

To guard against leaking machine-specific domains, internal paths, or signing identifiers without committing them to a public repository, create a gitignored file at:

```text
.githooks/local-deny-patterns.txt
```

Put one JavaScript regular expression per line (blank lines and `#` comments are ignored).

# Antigravity

The t3lite Go host supports Google's Antigravity CLI over ACP. The provider is disabled by default. Once the host has enabled the instance and installed the CLI, open **Settings → Providers** and sign in with Google. Complete the browser step, return to the same account, paste the code, and select **Connect** once.

A normal settings refresh does not open an ACP session. The host recognizes both legacy and current profile-local sign-ins. When the CLI stores its sign-in elsewhere, the host remembers the result of a profile-specific ACP check for up to 24 hours. This record is for display only; it cannot authorize a request. The presence of cached model names alone is not proof of sign-in.

If the status is uncertain, explicitly refresh the model list. The host can open an empty ACP session to check access and discover models without sending a model prompt. A temporary connection failure does not count as a logout. If the CLI requires authentication, sign in again.

**Usage → Limits** shows the remaining five-hour and weekly allowances and reset times that Google reports per model group. These percentages are neither context usage nor an AI credit balance. The Limits page and active usage widgets can refresh them automatically (five-minute client interval); manual refresh reuses results for 30 seconds. Only clients with `diagnostics:read` can request or receive this data. Ordinary configuration reads only use cached values.

This requires a managed personal OAuth profile without custom launch arguments. The host opens a separate, profile-bound ACP session and runs the local `/usage` command only when the CLI is at least 1.5.31 and advertises `usage` for that session. It never sends a fallback question to a model or uses the system-default `agy usage` account. Hosts keeping an older chat CLI can separately provision a verified official binary at `<base>/provider-managed/usage/antigravity` (`agy.exe` on Windows). Unsupported clients, missing quota data and unrecognized formats do not imply zero remaining.

Sign out through the account's menu. If the managed OAuth profile has no local sign-in file, the CLI must advertise ACP logout. The host does not use a global sign-out command or read a system keyring secret.

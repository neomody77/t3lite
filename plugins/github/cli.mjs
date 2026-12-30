import { execFile } from "node:child_process";
import fs from "node:fs";
import { buildExecEnv, githubService, parseGitHubRemoteUrl } from "./github-core.mjs";

function parseArgs(argv) {
  const positionals = [];
  const flags = {};
  for (let i = 0; i < argv.length; i += 1) {
    const token = argv[i];
    if (token === "--") {
      positionals.push(...argv.slice(i + 1));
      break;
    }
    if (!token.startsWith("--")) {
      positionals.push(token);
      continue;
    }
    const eqIdx = token.indexOf("=");
    if (eqIdx > 2) {
      const key = token.slice(2, eqIdx);
      const value = token.slice(eqIdx + 1);
      flags[key] = value;
      continue;
    }
    const key = token.slice(2);
    const next = argv[i + 1];
    if (next !== undefined && !next.startsWith("--")) {
      flags[key] = next;
      i += 1;
    } else {
      flags[key] = true;
    }
  }
  return { positionals, flags };
}

function readStdin() {
  return fs.readFileSync(0, "utf8");
}

function detectRepoFromCwd() {
  return new Promise((resolve) => {
    execFile(
      "git",
      ["remote", "get-url", "origin"],
      { cwd: process.cwd(), env: buildExecEnv(), timeout: 3_000 },
      (err, stdout) => {
        if (err) {
          resolve("");
          return;
        }
        const parsed = parseGitHubRemoteUrl(String(stdout || "").trim());
        resolve(parsed ? parsed.repo : "");
      },
    );
  });
}

async function resolveRepo(flags) {
  if (typeof flags.repo === "string" && flags.repo.trim()) {
    return flags.repo.trim();
  }
  const detected = await detectRepoFromCwd();
  if (detected) return detected;
  throw new Error("Missing --repo <owner/repo> (and could not detect GitHub origin remote in cwd).");
}

function resolveBody(flags) {
  if (flags.stdin) return readStdin();
  if (typeof flags.body === "string") return flags.body;
  return "";
}

function printUsage() {
  const text = [
    "Usage: node cli.mjs <command> [options]",
    "",
    "Commands:",
    "  status",
    "  repos [--remote]",
    "  repo list [--remote]",
    "  repo add <url-or-owner/repo> [--ssh|--gh|--no-clone] [--method auto|ssh|gh|track] [--dest <dir>] [--title <name>] [--no-project]",
    "  repo remove <repo-or-url>",
    "  notifications list [--repo <owner/repo>] [--all] [--participating] [--limit <n>]",
    "  notifications read (<threadId> | --all) [--repo <owner/repo>]",
    "  meta [--repo <owner/repo>]",
    "  pr list [--repo <owner/repo>] [--state open|closed|merged|all] [--search <q>] [--author <a>] [--limit <n>]",
    "  pr view <number> [--repo <owner/repo>]",
    "  pr diff <number> [--repo <owner/repo>]",
    "  pr checks <number> [--repo <owner/repo>]",
    "  pr create [--repo <owner/repo>] --title <t> [--body <b>|--stdin] [--head <h>] [--base <b>] [--draft] [--label a,b]",
    "  pr comment <number> [--repo <owner/repo>] (--body <b>|--stdin)",
    "  pr review <number> [--repo <owner/repo>] --event approve|comment|request-changes [--body <b>|--stdin]",
    "  pr merge <number> [--repo <owner/repo>] [--method squash|merge|rebase] [--delete-branch]",
    "  pr close|reopen|checkout <number> [--repo <owner/repo>]",
    "  issue list [--repo <owner/repo>] [--state open|closed|all] [--search <q>] [--label <l>] [--assignee <a>] [--limit <n>]",
    "  issue view <number> [--repo <owner/repo>]",
    "  issue create [--repo <owner/repo>] --title <t> [--body <b>|--stdin] [--label a,b] [--assignee u1,u2]",
    "  issue comment <number> [--repo <owner/repo>] (--body <b>|--stdin)",
    "  issue close|reopen <number> [--repo <owner/repo>] [--reason completed|\"not planned\"]",
    "  issue labels <number> [--repo <owner/repo>] [--add a,b] [--remove c,d]",
  ].join("\n");
  process.stderr.write(text + "\n");
}

async function main() {
  const { positionals, flags } = parseArgs(process.argv.slice(2));
  const [group, sub, arg3] = positionals;
  if (!group || group === "help" || flags.help) {
    printUsage();
    process.exit(group ? 0 : 1);
  }

  let result;
  if (group === "status") {
    result = await githubService.getStatus({ refresh: true });
  } else if (group === "repos") {
    result = await githubService.listRepos({ includeRemote: Boolean(flags.remote), refresh: true });
  } else if (group === "repo") {
    switch (sub) {
      case "list":
        result = await githubService.listRepos({ includeRemote: Boolean(flags.remote), refresh: true });
        break;
      case "add": {
        const input = positionals.slice(2).join(" ").trim();
        const method = flags["no-clone"]
          ? "track"
          : flags.ssh
            ? "ssh"
            : flags.gh
              ? "gh"
              : typeof flags.method === "string"
                ? flags.method
                : "auto";
        result = await githubService.addRepo({
          input,
          method,
          clone: !flags["no-clone"],
          destinationPath: typeof flags.dest === "string" ? flags.dest : undefined,
          title: typeof flags.title === "string" ? flags.title : undefined,
          registerProject: !flags["no-project"],
        });
        break;
      }
      case "remove":
      case "rm": {
        const repoTarget = positionals.slice(2).join(" ").trim() || (typeof flags.repo === "string" ? flags.repo : "");
        result = await githubService.removeRepo({ repo: repoTarget });
        break;
      }
      default:
        throw new Error(`Unknown repo subcommand: "${sub || ""}".`);
    }
  } else if (group === "notifications") {
    switch (sub) {
      case "list":
        result = await githubService.listNotifications({
          repo: typeof flags.repo === "string" ? flags.repo : "",
          all: Boolean(flags.all),
          participating: Boolean(flags.participating),
          limit: flags.limit,
          refresh: true,
        });
        break;
      case "read":
        result = await githubService.markNotificationRead({
          threadId: flags.all ? "" : arg3 || "",
          repo: typeof flags.repo === "string" ? flags.repo : "",
          all: Boolean(flags.all),
        });
        break;
      default:
        throw new Error(`Unknown notifications subcommand: "${sub || ""}".`);
    }
  } else if (group === "meta") {
    result = await githubService.getRepoMeta({ repo: await resolveRepo(flags), refresh: true });
  } else if (group === "pr") {
    const repo = await resolveRepo(flags);
    switch (sub) {
      case "list":
        result = await githubService.listPrs({
          repo,
          state: typeof flags.state === "string" ? flags.state : "open",
          search: typeof flags.search === "string" ? flags.search : "",
          author: typeof flags.author === "string" ? flags.author : "",
          limit: flags.limit,
          refresh: true,
        });
        break;
      case "view":
      case "get":
        result = await githubService.getPr({ repo, number: arg3, refresh: true });
        break;
      case "diff":
        result = await githubService.getPrDiff({ repo, number: arg3, maxBytes: flags["max-bytes"] });
        break;
      case "checks":
        result = await githubService.getPrChecks({ repo, number: arg3 });
        break;
      case "create":
        result = await githubService.createPr({
          repo,
          title: typeof flags.title === "string" ? flags.title : "",
          body: resolveBody(flags),
          head: typeof flags.head === "string" ? flags.head : undefined,
          base: typeof flags.base === "string" ? flags.base : undefined,
          draft: Boolean(flags.draft),
          labels: flags.label ?? flags.labels ?? [],
        });
        break;
      case "comment":
        result = await githubService.commentPr({ repo, number: arg3, body: resolveBody(flags) });
        break;
      case "review":
        result = await githubService.reviewPr({
          repo,
          number: arg3,
          event: typeof flags.event === "string" ? flags.event : "",
          body: resolveBody(flags),
        });
        break;
      case "merge":
        result = await githubService.mergePr({
          repo,
          number: arg3,
          method: typeof flags.method === "string" ? flags.method : "squash",
          deleteBranch: Boolean(flags["delete-branch"]),
        });
        break;
      case "close":
        result = await githubService.setPrState({ repo, number: arg3, state: "closed" });
        break;
      case "reopen":
        result = await githubService.setPrState({ repo, number: arg3, state: "open" });
        break;
      case "checkout":
        result = await githubService.checkoutPr({ repo, number: arg3 });
        break;
      default:
        throw new Error(`Unknown pr subcommand: "${sub || ""}".`);
    }
  } else if (group === "issue") {
    const repo = await resolveRepo(flags);
    switch (sub) {
      case "list":
        result = await githubService.listIssues({
          repo,
          state: typeof flags.state === "string" ? flags.state : "open",
          search: typeof flags.search === "string" ? flags.search : "",
          label: typeof flags.label === "string" ? flags.label : "",
          assignee: typeof flags.assignee === "string" ? flags.assignee : "",
          limit: flags.limit,
          refresh: true,
        });
        break;
      case "view":
      case "get":
        result = await githubService.getIssue({ repo, number: arg3, refresh: true });
        break;
      case "create":
        result = await githubService.createIssue({
          repo,
          title: typeof flags.title === "string" ? flags.title : "",
          body: resolveBody(flags),
          labels: flags.label ?? flags.labels ?? [],
          assignees: flags.assignee ?? flags.assignees ?? [],
        });
        break;
      case "comment":
        result = await githubService.commentIssue({ repo, number: arg3, body: resolveBody(flags) });
        break;
      case "close":
        result = await githubService.setIssueState({
          repo,
          number: arg3,
          state: "closed",
          reason: typeof flags.reason === "string" ? flags.reason : undefined,
        });
        break;
      case "reopen":
        result = await githubService.setIssueState({ repo, number: arg3, state: "open" });
        break;
      case "labels":
        result = await githubService.editIssueLabels({
          repo,
          number: arg3,
          addLabels: flags.add ?? [],
          removeLabels: flags.remove ?? [],
        });
        break;
      default:
        throw new Error(`Unknown issue subcommand: "${sub || ""}".`);
    }
  } else {
    throw new Error(`Unknown command: "${group}".`);
  }

  process.stdout.write(JSON.stringify(result, null, 2) + "\n");
}

main().catch((err) => {
  process.stderr.write((err instanceof Error ? err.message : String(err)) + "\n");
  process.exit(1);
});

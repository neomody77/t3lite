import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import readline from "node:readline";
import test from "node:test";
import { fileURLToPath } from "node:url";
import {
  createGitHubService,
  normalizeBranch,
  normalizeNumber,
  normalizeRepo,
  normalizeStringList,
  parseGitHubRemoteUrl,
  parseRepoAddInput,
} from "./github-core.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

function makeMockGhScript(tmpDir) {
  const binPath = path.join(tmpDir, "mock-gh");
  const script = `#!/usr/bin/env node
const args = process.argv.slice(2);
if (args[0] === "--version") {
  console.log("gh version 2.99.0 (mock)");
  process.exit(0);
}
if (args[0] === "auth" && args[1] === "status") {
  console.log("github.com\\n  ✓ Logged in to github.com account mockuser (keyring)");
  process.exit(0);
}
if (args[0] === "pr" && args[1] === "list") {
  console.log(JSON.stringify([{
    number: 42,
    title: "Add mock PR",
    state: "OPEN",
    isDraft: false,
    author: { login: "alice" },
    headRefName: "feat/mock",
    baseRefName: "main",
    labels: [{ name: "enhancement", color: "a2eeef" }],
    reviewDecision: "APPROVED",
    updatedAt: "2026-12-27T00:00:00Z",
    createdAt: "2026-12-26T00:00:00Z",
    url: "https://github.com/octo/demo/pull/42",
    additions: 12,
    deletions: 3,
    changedFiles: 2,
    comments: [{ id: "c1" }],
    statusCheckRollup: [{ status: "COMPLETED", conclusion: "SUCCESS", name: "ci" }],
  }]));
  process.exit(0);
}
if (args[0] === "issue" && args[1] === "list") {
  console.log(JSON.stringify([{
    number: 7,
    title: "Mock issue",
    state: "OPEN",
    stateReason: "",
    author: { login: "bob" },
    labels: [],
    assignees: [],
    milestone: null,
    updatedAt: "2026-12-27T00:00:00Z",
    createdAt: "2026-12-25T00:00:00Z",
    url: "https://github.com/octo/demo/issues/7",
    comments: [],
  }]));
  process.exit(0);
}
console.error("Unexpected mock gh args: " + JSON.stringify(args));
process.exit(2);
`;
  fs.writeFileSync(binPath, script, { mode: 0o755 });
  return binPath;
}

test("parseGitHubRemoteUrl handles SSH, ssh://, HTTPS, enterprise hosts, and invalid URLs", () => {
  assert.deepEqual(parseGitHubRemoteUrl("git@github.com:neomody77/t3lite.git"), {
    host: "github.com",
    owner: "neomody77",
    name: "t3lite",
    repo: "neomody77/t3lite",
  });
  assert.deepEqual(parseGitHubRemoteUrl("ssh://git@github.com/neomody77/t3lite.git"), {
    host: "github.com",
    owner: "neomody77",
    name: "t3lite",
    repo: "neomody77/t3lite",
  });
  assert.deepEqual(parseGitHubRemoteUrl("https://github.com/neomody77/t3lite"), {
    host: "github.com",
    owner: "neomody77",
    name: "t3lite",
    repo: "neomody77/t3lite",
  });
  assert.deepEqual(parseGitHubRemoteUrl("https://token@github.com/neomody77/t3lite.git/"), {
    host: "github.com",
    owner: "neomody77",
    name: "t3lite",
    repo: "neomody77/t3lite",
  });
  assert.deepEqual(parseGitHubRemoteUrl("git@ghe.example.com:org/repo.git"), {
    host: "ghe.example.com",
    owner: "org",
    name: "repo",
    repo: "ghe.example.com/org/repo",
  });
  assert.equal(parseGitHubRemoteUrl("/local/path/repo"), null);
  assert.equal(parseGitHubRemoteUrl("https://github.com/only-owner"), null);
  assert.equal(parseGitHubRemoteUrl(""), null);
});

test("input validators reject flag injection and malformed values", () => {
  assert.equal(normalizeRepo("octo/demo.git"), "octo/demo");
  assert.equal(normalizeRepo("ghe.example.com/org/demo"), "ghe.example.com/org/demo");
  assert.throws(() => normalizeRepo("--repo=bad/x"));
  assert.throws(() => normalizeRepo("octo/-bad"));
  assert.throws(() => normalizeRepo("not-a-repo"));

  assert.equal(normalizeNumber("#42"), 42);
  assert.equal(normalizeNumber("7"), 7);
  assert.throws(() => normalizeNumber("0"));
  assert.throws(() => normalizeNumber("-1"));
  assert.throws(() => normalizeNumber("42abc"));

  assert.equal(normalizeBranch("feat/new-ui"), "feat/new-ui");
  assert.throws(() => normalizeBranch("--head"));
  assert.throws(() => normalizeBranch("bad branch"));

  assert.deepEqual(normalizeStringList("bug, enhancement, bug", "label"), ["bug", "enhancement"]);
  assert.throws(() => normalizeStringList(["ok", "--delete"], "label"));
});

test("service discovers repos, normalizes checks, handles non-zero checks exit, caches, and invalidates", async () => {
  const calls = [];
  let prListCalls = 0;

  const svc = createGitHubService({
    loadContext: () => ({
      config: {
        ghBinary: "/mock/gh",
        defaultRepos: ["org/default-repo"],
        cacheTtlSec: "60",
      },
      projects: [
        { id: "p1", title: "T3Lite", workspaceRoot: "/work/t3lite" },
        { id: "p2", title: "NoGit", workspaceRoot: "/work/nogit" },
      ],
    }),
    execFileImpl: async (file, args, opts) => {
      calls.push({ file, args, cwd: opts?.cwd });
      if (file === "git") {
        if (args[1] === "/work/t3lite" && args[2] === "remote" && args[3] === "get-url") {
          return { stdout: "git@github.com:neomody77/t3lite.git\n", stderr: "" };
        }
        if (args[1] === "/work/t3lite" && args[2] === "branch") {
          return { stdout: "feat/gh\n", stderr: "" };
        }
        throw new Error("not a git repo");
      }
      if (args[0] === "pr" && args[1] === "list") {
        prListCalls += 1;
        return {
          stdout: JSON.stringify([
            {
              number: 10,
              title: "PR Ten",
              state: "OPEN",
              isDraft: false,
              author: { login: "dev" },
              headRefName: "feat/ten",
              baseRefName: "main",
              labels: [],
              reviewDecision: "",
              updatedAt: "2026-12-27T01:00:00Z",
              createdAt: "2026-12-27T00:00:00Z",
              url: "https://github.com/neomody77/t3lite/pull/10",
              additions: 5,
              deletions: 2,
              changedFiles: 1,
              comments: [{ id: 1 }, { id: 2 }],
              statusCheckRollup: [
                { status: "COMPLETED", conclusion: "SUCCESS", name: "build", detailsUrl: "https://example.com/1" },
                { state: "FAILURE", context: "lint", targetUrl: "https://example.com/2" },
                { status: "IN_PROGRESS", conclusion: "", name: "e2e" },
              ],
            },
          ]),
          stderr: "",
        };
      }
      if (args[0] === "pr" && args[1] === "checks") {
        const err = new Error("exit 8");
        err.code = 8;
        err.stdout = JSON.stringify([
          { name: "test", bucket: "pending", state: "PENDING", workflow: "CI", link: "https://example.com/3" },
          { name: "lint", bucket: "fail", state: "FAILURE", workflow: "CI", link: "https://example.com/4" },
          { name: "fmt", bucket: "pass", state: "SUCCESS", workflow: "CI", link: "https://example.com/5" },
        ]);
        err.stderr = "";
        throw err;
      }
      if (args[0] === "pr" && args[1] === "diff") {
        return { stdout: "a".repeat(2048) + "你".repeat(20), stderr: "" };
      }
      if (args[0] === "pr" && args[1] === "comment") {
        return { stdout: "https://github.com/neomody77/t3lite/pull/10#issuecomment-1\n", stderr: "" };
      }
      if (args[0] === "pr" && args[1] === "review") {
        return { stdout: "", stderr: "" };
      }
      if (args[0] === "pr" && args[1] === "checkout") {
        return { stdout: "Switched to branch 'feat/ten'\n", stderr: "" };
      }
      if (args[0] === "issue" && args[1] === "create") {
        return { stdout: "https://github.com/neomody77/t3lite/issues/99\n", stderr: "" };
      }
      if (args[0] === "issue" && args[1] === "close") {
        return { stdout: "", stderr: "" };
      }
      throw new Error(`Unexpected call: ${file} ${args.join(" ")}`);
    },
  });

  const { repos } = await svc.listRepos();
  assert.equal(repos.length, 2);
  assert.equal(repos[0].repo, "neomody77/t3lite");
  assert.equal(repos[0].projectId, "p1");
  assert.equal(repos[0].currentBranch, "feat/gh");
  assert.equal(repos[1].repo, "org/default-repo");
  assert.equal(repos[1].source, "config");

  const list1 = await svc.listPrs({ repo: "neomody77/t3lite" });
  assert.equal(list1.items[0].commentCount, 2);
  assert.deepEqual(list1.items[0].checksSummary, { total: 3, pass: 1, fail: 1, pending: 1 });

  // Cache hit
  await svc.listPrs({ repo: "neomody77/t3lite" });
  assert.equal(prListCalls, 1);

  // Forced refresh bypasses cache
  await svc.listPrs({ repo: "neomody77/t3lite", refresh: true });
  assert.equal(prListCalls, 2);

  // Mutation invalidates cache for repo
  await svc.commentPr({ repo: "neomody77/t3lite", number: 10, body: "LGTM" });
  await svc.listPrs({ repo: "neomody77/t3lite" });
  assert.equal(prListCalls, 3);

  // Review validation
  await assert.rejects(() => svc.reviewPr({ repo: "neomody77/t3lite", number: 10, event: "request-changes", body: "" }));
  await assert.rejects(() => svc.reviewPr({ repo: "neomody77/t3lite", number: 10, event: "comment", body: "  " }));
  const approved = await svc.reviewPr({ repo: "neomody77/t3lite", number: 10, event: "approve" });
  assert.equal(approved.ok, true);

  // Non-zero exit code with JSON stdout for pr checks
  const checks = await svc.getPrChecks({ repo: "neomody77/t3lite", number: 10 });
  assert.deepEqual(checks.checksSummary, { total: 3, pass: 1, fail: 1, pending: 1 });

  // Diff truncation stays valid UTF-8
  const diff = await svc.getPrDiff({ repo: "neomody77/t3lite", number: 10, maxBytes: 2050 });
  assert.equal(diff.truncated, true);
  assert.ok(Buffer.byteLength(diff.diff, "utf8") <= 2050);

  // Checkout uses matched workspaceRoot and errors for unlinked repo
  const checkedOut = await svc.checkoutPr({ repo: "neomody77/t3lite", number: 10 });
  assert.equal(checkedOut.workspaceRoot, "/work/t3lite");
  await assert.rejects(() => svc.checkoutPr({ repo: "org/default-repo", number: 5 }), /not linked/);

  // Issue create parses URL number & close invalidates repo cache
  const created = await svc.createIssue({ repo: "neomody77/t3lite", title: "Bug" });
  assert.equal(created.number, 99);
  await svc.setIssueState({ repo: "neomody77/t3lite", number: 99, state: "closed", reason: "completed" });
});

test("server.mjs stdio JSON-RPC and cli.mjs work end-to-end with mock gh", async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-gh-test-"));
  try {
    const mockGh = makeMockGhScript(tmpDir);
    const ctxFile = path.join(tmpDir, "context.json");
    fs.writeFileSync(
      ctxFile,
      JSON.stringify({
        pluginId: "github",
        pluginDir: __dirname,
        baseDir: tmpDir,
        config: { ghBinary: mockGh, defaultRepos: ["octo/demo"], cacheTtlSec: "0" },
        projects: [],
      }),
    );

    const env = { ...process.env, T3LITE_PLUGIN_CONTEXT_GITHUB: ctxFile };
    const child = spawn(process.execPath, [path.join(__dirname, "server.mjs")], {
      env,
      stdio: ["pipe", "pipe", "pipe"],
    });
    const rl = readline.createInterface({ input: child.stdout });
    const responses = new Map();
    rl.on("line", (line) => {
      const msg = JSON.parse(line);
      const resolver = responses.get(msg.id);
      if (resolver) {
        responses.delete(msg.id);
        resolver(msg);
      }
    });

    const rpc = (id, method, params) =>
      new Promise((resolve) => {
        responses.set(id, resolve);
        child.stdin.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n");
      });

    const statusRes = await rpc(1, "github.status", {});
    assert.equal(statusRes.result.ghInstalled, true);
    assert.equal(statusRes.result.authenticated, true);
    assert.equal(statusRes.result.account, "mockuser");

    const prRes = await rpc(2, "github.pr.list", { repo: "octo/demo" });
    assert.equal(prRes.result.items.length, 1);
    assert.equal(prRes.result.items[0].number, 42);
    assert.equal(prRes.result.items[0].commentCount, 1);

    const issueRes = await rpc(3, "github.issue.list", { repo: "octo/demo" });
    assert.equal(issueRes.result.items.length, 1);
    assert.equal(issueRes.result.items[0].number, 7);

    const errRes = await rpc(4, "github.unknown", {});
    assert.equal(errRes.error.code, -32601);

    child.stdin.end();
    await new Promise((resolve) => child.once("close", resolve));

    const cliOut = await new Promise((resolve, reject) => {
      execFile(
        process.execPath,
        [path.join(__dirname, "cli.mjs"), "pr", "list", "--repo", "octo/demo"],
        { env },
        (err, stdout, stderr) => {
          if (err) return reject(new Error(stderr || err.message));
          resolve(stdout);
        },
      );
    });
    const parsed = JSON.parse(cliOut);
    assert.equal(parsed.items[0].title, "Add mock PR");

    // End-to-end CLI repo add (track) & remove simulating session usage.
    const addOut = await new Promise((resolve, reject) => {
      execFile(
        process.execPath,
        [path.join(__dirname, "cli.mjs"), "repo", "add", "octo/session-repo", "--no-clone"],
        { env },
        (err, stdout, stderr) => {
          if (err) return reject(new Error(stderr || err.message));
          resolve(stdout);
        },
      );
    });
    const added = JSON.parse(addOut);
    assert.equal(added.ok, true);
    assert.equal(added.repo, "octo/session-repo");
    assert.equal(added.method, "track");
    assert.equal(added.cloned, false);

    const rmOut = await new Promise((resolve, reject) => {
      execFile(
        process.execPath,
        [path.join(__dirname, "cli.mjs"), "repo", "remove", "octo/session-repo"],
        { env },
        (err, stdout, stderr) => {
          if (err) return reject(new Error(stderr || err.message));
          resolve(stdout);
        },
      );
    });
    const removed = JSON.parse(rmOut);
    assert.equal(removed.ok, true);
    assert.equal(removed.removed, true);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test("parseRepoAddInput parses SSH, ssh://, aliases, clone commands, HTTPS, shorthand, and rejects injection", () => {
  assert.deepEqual(parseRepoAddInput("git@github.com:octo/app.git"), {
    inputKind: "ssh",
    host: "github.com",
    owner: "octo",
    name: "app",
    repo: "octo/app",
    sshUrl: "git@github.com:octo/app.git",
    httpsUrl: "https://github.com/octo/app.git",
    method: "ssh",
  });
  const alias = parseRepoAddInput("git@github-work:org/svc.git", "auto");
  assert.equal(alias.method, "ssh");
  assert.equal(alias.repo, "org/svc");
  assert.equal(alias.sshUrl, "git@github-work:org/svc.git");

  const sshScheme = parseRepoAddInput("ssh://git@github.com/octo/ssh-app.git");
  assert.equal(sshScheme.method, "ssh");
  assert.equal(sshScheme.repo, "octo/ssh-app");

  const gitCmd = parseRepoAddInput("git clone git@github.com:octo/cloned.git");
  assert.equal(gitCmd.method, "ssh");
  assert.equal(gitCmd.repo, "octo/cloned");

  const ghCmd = parseRepoAddInput("gh repo clone octo/ghapp");
  assert.equal(ghCmd.method, "gh");
  assert.equal(ghCmd.repo, "octo/ghapp");

  const https = parseRepoAddInput("https://github.com/octo/web.git", "auto");
  assert.equal(https.method, "gh");
  assert.equal(https.repo, "octo/web");

  assert.equal(parseRepoAddInput("octo/track-only", "track").method, "track");
  assert.throws(() => parseRepoAddInput("--upload-pack=bad"));
  assert.throws(() => parseRepoAddInput("octo/bad extra"));
  assert.throws(() => parseRepoAddInput("octo/app", "ftp"));
});

test("addRepo clones via SSH and gh, reuses matching checkout, registers project, tracks, and removes", async () => {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "t3lite-gh-add-"));
  try {
    const cloneBase = path.join(tmpDir, "repos");
    fs.mkdirSync(cloneBase, { recursive: true });
    const execCalls = [];
    const hostCalls = [];

    const svc = createGitHubService({
      loadContext: () => ({
        baseDir: tmpDir,
        config: { ghBinary: "/mock/gh", cloneBaseDir: cloneBase, cacheTtlSec: "0" },
        projects: [],
      }),
      execFileImpl: async (file, args) => {
        execCalls.push({ file, args });
        if (file === "git" && args[0] === "clone") {
          const dest = args[args.length - 1];
          fs.mkdirSync(path.join(dest, ".git"), { recursive: true });
          return { stdout: "", stderr: "" };
        }
        if (file === "/mock/gh" && args[0] === "repo" && args[1] === "clone") {
          const dest = args[3];
          fs.mkdirSync(path.join(dest, ".git"), { recursive: true });
          return { stdout: "", stderr: "" };
        }
        if (file === "git" && args[2] === "remote" && args[3] === "get-url") {
          const cwd = args[1];
          if (cwd.endsWith("ssh-app")) return { stdout: "git@github.com:octo/ssh-app.git\n", stderr: "" };
          if (cwd.endsWith("gh-app")) return { stdout: "https://github.com/octo/gh-app.git\n", stderr: "" };
        }
        if (file === "git" && args[2] === "branch") {
          return { stdout: "main\n", stderr: "" };
        }
        throw new Error(`unexpected exec: ${file} ${args.join(" ")}`);
      },
      callHostImpl: async (method, params) => {
        hostCalls.push({ method, params });
        if (method === "core.workspace.listProjects") return { projects: [] };
        if (method === "core.workspace.addProject") {
          return { project: { id: `proj-${path.basename(params.workspaceRoot)}`, ...params }, created: true };
        }
        return null;
      },
    });

    const sshRes = await svc.addRepo({ input: "git@github.com:octo/ssh-app.git", method: "ssh" });
    assert.equal(sshRes.cloned, true);
    assert.equal(sshRes.method, "ssh");
    assert.equal(sshRes.projectRegistered, true);
    assert.equal(sshRes.workspaceRoot, path.join(cloneBase, "ssh-app"));
    assert.deepEqual(execCalls[0], {
      file: "git",
      args: ["clone", "--", "git@github.com:octo/ssh-app.git", path.join(cloneBase, "ssh-app")],
    });

    // Re-adding the same repo reuses existing checkout idempotently.
    const reuseRes = await svc.addRepo({ input: "octo/ssh-app", method: "ssh" });
    assert.equal(reuseRes.cloned, false);
    assert.equal(reuseRes.reusedExisting, true);

    const ghRes = await svc.addRepo({ input: "octo/gh-app", method: "gh" });
    assert.equal(ghRes.cloned, true);
    assert.equal(ghRes.method, "gh");
    assert.equal(ghRes.projectRegistered, true);
    assert.equal(ghRes.workspaceRoot, path.join(cloneBase, "gh-app"));
    assert.ok(hostCalls.some((c) => c.method === "core.workspace.addProject" && c.params.title === "gh-app"));

    const trackRes = await svc.addRepo({ input: "octo/tracked", clone: false });
    assert.equal(trackRes.method, "track");
    assert.equal(trackRes.cloned, false);

    const listed = await svc.listRepos({ refresh: true });
    assert.equal(listed.defaultCloneBaseDir, cloneBase);
    assert.deepEqual(
      listed.repos.map((r) => [r.repo, r.source]),
      [
        ["octo/gh-app", "cloned"],
        ["octo/ssh-app", "cloned"],
        ["octo/tracked", "saved"],
      ],
    );

    const rmRes = await svc.removeRepo({ repo: "octo/tracked" });
    assert.equal(rmRes.removed, true);
    const afterRm = await svc.listRepos({ refresh: true });
    assert.equal(afterRm.repos.length, 2);
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test("listNotifications extracts PR/Issue links and markNotificationRead calls gh api", async () => {
  const ghCalls = [];
  const svc = createGitHubService({
    loadContext: () => ({
      config: { ghBinary: "/mock/gh", cacheTtlSec: "60" },
      projects: [],
    }),
    execFileImpl: async (_file, args) => {
      ghCalls.push(args);
      if (args[0] === "api" && args[1]?.includes("/notifications?")) {
        return {
          stdout: JSON.stringify([
            {
              id: "1001",
              unread: true,
              reason: "review_requested",
              updated_at: "2026-12-28T10:00:00Z",
              repository: { full_name: "octo/demo", html_url: "https://github.com/octo/demo" },
              subject: {
                type: "PullRequest",
                title: "Fix sync",
                url: "https://api.github.com/repos/octo/demo/pulls/42",
              },
            },
            {
              id: "1002",
              unread: true,
              reason: "mention",
              updated_at: "2026-12-28T09:00:00Z",
              repository: { full_name: "octo/demo", html_url: "https://github.com/octo/demo" },
              subject: {
                type: "Issue",
                title: "Add dashboard",
                url: "https://api.github.com/repos/octo/demo/issues/7",
              },
            },
          ]),
          stderr: "",
        };
      }
      if (args[0] === "api" && args[1] === "--method") {
        return { stdout: "", stderr: "" };
      }
      throw new Error(`unexpected gh args: ${args.join(" ")}`);
    },
  });

  const list = await svc.listNotifications({ limit: 10 });
  assert.equal(list.items.length, 2);
  assert.equal(list.items[0].kind, "pr");
  assert.equal(list.items[0].number, 42);
  assert.equal(list.items[0].pluginPath, "octo/demo/pr/42");
  assert.equal(list.items[0].url, "https://github.com/octo/demo/pull/42");
  assert.equal(list.items[1].kind, "issue");
  assert.equal(list.items[1].number, 7);
  assert.equal(list.items[1].pluginPath, "octo/demo/issue/7");
  assert.equal(list.items[1].url, "https://github.com/octo/demo/issues/7");

  await svc.markNotificationRead({ threadId: "1001" });
  assert.deepEqual(ghCalls.at(-1), ["api", "--method", "PATCH", "/notifications/threads/1001"]);

  await svc.markNotificationRead({ all: true, repo: "octo/demo" });
  assert.deepEqual(ghCalls.at(-1), ["api", "--method", "PUT", "/repos/octo/demo/notifications", "-f", "read=true"]);
});

#!/usr/bin/env node
// Pure Node.js pre-push security & data-leak scanner (zero external dependencies).
// Modes:
//   (default)   Git pre-push hook mode; reads "<local_ref> <local_sha> <remote_ref> <remote_sha>" lines from stdin.
//   --all       Scan every git-tracked file in the repository.
//   --staged    Scan every staged added/copied/modified/renamed file.
//
// Escape hatch: add "security-check: allow" on a verified synthetic fixture line.
// Machine-local private patterns: place regexes (one per line) in gitignored .githooks/local-deny-patterns.txt.

import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import readline from "node:readline";

const ZERO_SHA = "0000000000000000000000000000000000000000";
const MAX_FILE_BYTES = 5 * 1024 * 1024; // 5 MiB
const ALLOW_MARKER = "security-check: allow";

const OVERSIZED_ALLOWLIST = [
  /^clients\/[^/]+\/deps\/[^/]+\.tgz$/,
  /^clients\/mobile\/modules\/t3-highlights\/Vendor\/highlights\/highlights\.c$/,
  /^clients\/mobile\/modules\/t3-terminal\/Vendor\/libghostty\/GhosttyKit\.xcframework\/[^/]+\/libghostty-fat\.a$/,
  /^patches\/@cursor__sdk@1\.4\.2\.patch$/,
];

const SKIP_CONTENT_FILES = new Set(["pnpm-lock.yaml", "go.sum", "package-lock.json", "yarn.lock"]);

const FORBIDDEN_PATH_RULES = [
  {
    rule: "forbidden-env-file",
    test: (p) => {
      const base = path.posix.basename(p);
      if (base === ".env.example" || base === ".env.template" || base === ".env.sample") {
        return false;
      }
      return base === ".env" || base.startsWith(".env.");
    },
  },
  {
    rule: "forbidden-key-or-cert",
    test: (p) =>
      /\.(?:pem|key|p12|pfx|jks|keystore|p8|mobileprovision)$/i.test(p) ||
      /(?:^|\/)id_(?:rsa|ed25519|ecdsa|dsa)$/.test(p),
  },
  {
    rule: "forbidden-database-file",
    test: (p) => /\.(?:sqlite|sqlite3|db|db-wal|db-shm)$/i.test(p),
  },
  {
    rule: "forbidden-private-json",
    test: (p) => /(?:^|\/)(?:rtc-web|identity|auth-state|credentials|secrets)\.json$/i.test(p),
  },
  {
    rule: "forbidden-build-artifact",
    test: (p) =>
      /(?:^|\/)clients\/macos\/(?:\.build|dist)\//.test(p) ||
      /(?:^|\/)packages\/tailcat\/(?:bin|\.tools)\//.test(p) ||
      /(?:^|\/)\.githooks\/local-deny-patterns\.txt$/.test(p),
  },
];

const SECRET_PATTERNS = [
  {
    rule: "private-key-header",
    regex: /-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP |ENCRYPTED )?PRIVATE KEY-----/,
  },
  {
    rule: "tailcat-capability",
    regex: /\btc[0-9a-f]{40,}\b/,
  },
  {
    rule: "tailcat-url",
    regex: /tailcat:\/\/[^\s"'`]{20,}/,
  },
  {
    rule: "tailscale-key",
    regex: /\btskey-(?:auth|api|client|ephemeral)-[A-Za-z0-9_-]{12,}\b/,
  },
  {
    rule: "github-token",
    regex: /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{30,}\b/,
  },
  {
    rule: "github-pat",
    regex: /\bgithub_pat_[A-Za-z0-9_]{22,}\b/,
  },
  {
    rule: "aws-access-key",
    regex: /\b(?:AKIA|ASIA)[0-9A-Z]{16}\b/,
  },
  {
    rule: "openai-or-anthropic-key",
    regex: /\bsk-(?:proj-|ant-api\d+-)[A-Za-z0-9_-]{20,}\b/,
  },
  {
    rule: "live-secret-key",
    regex: /\bsk_live_[0-9A-Za-z]{20,}\b/,
  },
  {
    rule: "google-api-key",
    regex: /\bAIza[0-9A-Za-z_-]{35}\b/,
  },
  {
    rule: "slack-token",
    regex: /\bxox[baprs]-[0-9A-Za-z-]{10,}\b/,
  },
  {
    rule: "linear-api-key",
    regex: /\blin_api_[A-Za-z0-9]{20,}\b/,
  },
  {
    rule: "hardcoded-bearer-token",
    skipTests: true,
    regex:
      /Authorization["']?\s*[:=]\s*["']Bearer\s+(?!<|example|dummy|test|fake|redacted|\$|\{)[A-Za-z0-9._-]{24,}["']/i,
  },
  {
    rule: "hardcoded-secret-assignment",
    skipTests: true,
    regex:
      /(?:api[_-]?key|secret[_-]?key|access[_-]?token|auth[_-]?token|private[_-]?key|client[_-]?secret|signing[_-]?secret|bootstrap[_-]?token|pairing[_-]?token|webhook[_-]?secret|db[_-]?password)\s*[:=]\s*["'](?!(?:example|dummy|test|fake|sample|placeholder|redacted|changeme|xxxxxx|your[_-]|\$\{))[A-Za-z0-9+/=._-]{20,}["']/i,
  },
  {
    rule: "jwt-token",
    skipTests: true,
    regex: /\beyJ[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}\b/,
  },
  {
    rule: "hardcoded-user-home-path",
    skipTests: true,
    regex:
      /(?:\/Users\/|\/home\/)(?!(?:example|user|username|you|yourname|me|alice|bob|dev|developer|expo|runner|ci|test|ubuntu|ec2-user|root|runneradmin|linuxbrew)\b)[A-Za-z0-9._-]+\//,
  },
];

function isTestOrFixturePath(filePath) {
  return (
    /(?:^|\/)(?:testdata|__tests__|__fixtures__|fixtures)\//.test(filePath) ||
    /\.(?:test|spec|testkit)\.[A-Za-z0-9]+$/.test(filePath) ||
    /_test\.go$/.test(filePath)
  );
}

function normalizePosixPath(filePath) {
  return filePath.replaceAll("\\", "/");
}

function isBinaryBuffer(buf) {
  const sampleLen = Math.min(buf.length, 8192);
  for (let i = 0; i < sampleLen; i++) {
    if (buf[i] === 0) return true;
  }
  return false;
}

function loadLocalDenyPatterns(repoRoot) {
  const denyPath = path.join(repoRoot, ".githooks", "local-deny-patterns.txt");
  if (!fs.existsSync(denyPath)) return [];
  const raw = fs.readFileSync(denyPath, "utf8");
  const patterns = [];
  for (const line of raw.split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith("#")) continue;
    try {
      patterns.push({
        rule: "local-deny-pattern",
        regex: new RegExp(trimmed),
      });
    } catch (err) {
      throw new Error(`Invalid regex in .githooks/local-deny-patterns.txt: ${err.message}`);
    }
  }
  return patterns;
}

export function scanPathRules(rawPath, sizeBytes) {
  const filePath = normalizePosixPath(rawPath);
  const findings = [];
  for (const rule of FORBIDDEN_PATH_RULES) {
    if (rule.test(filePath)) {
      findings.push({ file: filePath, line: 0, rule: rule.rule });
    }
  }
  if (
    typeof sizeBytes === "number" &&
    sizeBytes > MAX_FILE_BYTES &&
    !OVERSIZED_ALLOWLIST.some((re) => re.test(filePath))
  ) {
    findings.push({ file: filePath, line: 0, rule: "oversized-file" });
  }
  return findings;
}

export function scanTextContent(rawPath, text, localPatterns = []) {
  const filePath = normalizePosixPath(rawPath);
  const base = path.posix.basename(filePath);
  if (SKIP_CONTENT_FILES.has(base)) return [];
  const isTestFile = isTestOrFixturePath(filePath);
  const findings = [];
  const lines = text.split(/\r?\n/);

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (line.includes(ALLOW_MARKER)) continue;
    for (const pattern of SECRET_PATTERNS) {
      if (pattern.skipTests && isTestFile) continue;
      if (pattern.regex.test(line)) {
        findings.push({ file: filePath, line: i + 1, rule: pattern.rule });
      }
    }
    for (const pattern of localPatterns) {
      if (pattern.regex.test(line)) {
        findings.push({ file: filePath, line: i + 1, rule: pattern.rule });
      }
    }
  }
  return findings;
}

export function scanBuffer(rawPath, buf, localPatterns = []) {
  const findings = scanPathRules(rawPath, buf.length);
  if (!isBinaryBuffer(buf)) {
    findings.push(...scanTextContent(rawPath, buf.toString("utf8"), localPatterns));
  }
  return findings;
}

function runGit(repoRoot, args, options = {}) {
  return execFileSync("git", args, {
    cwd: repoRoot,
    maxBuffer: 64 * 1024 * 1024,
    ...options,
  });
}

function splitNull(buf) {
  return buf
    .toString("utf8")
    .split("\0")
    .filter((item) => item.length > 0);
}

function getRepoRoot() {
  return runGit(process.cwd(), ["rev-parse", "--show-toplevel"], { encoding: "utf8" }).trim();
}

function scanBlob(repoRoot, refSpec, displayPath, localPatterns) {
  const sizeOut = runGit(repoRoot, ["cat-file", "-s", refSpec], { encoding: "utf8" }).trim();
  const size = Number.parseInt(sizeOut, 10);
  const pathFindings = scanPathRules(displayPath, Number.isFinite(size) ? size : 0);
  if (pathFindings.some((f) => f.rule === "oversized-file")) {
    return pathFindings;
  }
  const buf = runGit(repoRoot, ["cat-file", "-p", refSpec]);
  if (isBinaryBuffer(buf)) return pathFindings;
  return [...pathFindings, ...scanTextContent(displayPath, buf.toString("utf8"), localPatterns)];
}

function scanAllTracked(repoRoot, localPatterns) {
  const files = splitNull(runGit(repoRoot, ["ls-files", "-z"]));
  const findings = [];
  for (const rel of files) {
    const full = path.join(repoRoot, rel);
    if (!fs.existsSync(full)) continue;
    const stat = fs.lstatSync(full);
    if (!stat.isFile()) continue;
    const pathFindings = scanPathRules(rel, stat.size);
    findings.push(...pathFindings);
    if (stat.size <= MAX_FILE_BYTES) {
      const buf = fs.readFileSync(full);
      if (!isBinaryBuffer(buf)) {
        findings.push(...scanTextContent(rel, buf.toString("utf8"), localPatterns));
      }
    }
  }
  return { scanned: files.length, findings };
}

function scanStaged(repoRoot, localPatterns) {
  const files = splitNull(
    runGit(repoRoot, ["diff", "--cached", "--name-only", "--diff-filter=ACMR", "-z"]),
  );
  const findings = [];
  for (const rel of files) {
    findings.push(...scanBlob(repoRoot, `:${rel}`, rel, localPatterns));
  }
  return { scanned: files.length, findings };
}

async function scanCommitDiffAddedLines(repoRoot, commitSha, localPatterns) {
  const child = spawn(
    "git",
    ["diff-tree", "--root", "-p", "--no-color", "--no-ext-diff", "-U0", commitSha],
    { cwd: repoRoot, stdio: ["ignore", "pipe", "pipe"] },
  );
  let stderr = "";
  child.stderr.on("data", (chunk) => {
    stderr += chunk.toString("utf8");
  });
  const rl = readline.createInterface({ input: child.stdout, crlfDelay: Infinity });
  const findings = [];
  let currentFile = null;
  let lineNum = 0;

  for await (const rawLine of rl) {
    if (rawLine.startsWith("+++ b/")) {
      currentFile = normalizePosixPath(rawLine.slice(6));
      continue;
    }
    if (rawLine.startsWith("+++ /dev/null")) {
      currentFile = null;
      continue;
    }
    if (rawLine.startsWith("@@ ")) {
      const match = /\+(\d+)/.exec(rawLine);
      lineNum = match ? Number.parseInt(match[1], 10) : 0;
      continue;
    }
    if (currentFile && rawLine.startsWith("+") && !rawLine.startsWith("+++")) {
      const content = rawLine.slice(1);
      if (!SKIP_CONTENT_FILES.has(path.posix.basename(currentFile))) {
        const lineFindings = scanTextContent(currentFile, content, localPatterns);
        for (const f of lineFindings) {
          findings.push({
            file: `${commitSha.slice(0, 8)}:${f.file}`,
            line: lineNum,
            rule: f.rule,
          });
        }
      }
      lineNum++;
    }
  }
  const code = await new Promise((resolve, reject) => {
    child.on("error", reject);
    child.on("close", resolve);
  });
  if (code !== 0) {
    throw new Error(`git diff-tree failed (${code}): ${stderr.trim()}`);
  }
  return findings;
}

async function scanPrePush(repoRoot, stdinText, localPatterns) {
  const lines = stdinText
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);
  const seen = new Set();
  const findings = [];
  let scanned = 0;

  for (const line of lines) {
    const parts = line.split(/\s+/);
    if (parts.length < 4) continue;
    const [, localSha, , remoteSha] = parts;
    if (!localSha || localSha === ZERO_SHA) continue;

    // 1. Scan files changed in pushed commits (or full tree on initial push).
    if (remoteSha === ZERO_SHA) {
      const treeFiles = splitNull(runGit(repoRoot, ["ls-tree", "-r", "--name-only", "-z", localSha]));
      for (const rel of treeFiles) {
        const key = `${localSha}:${rel}`;
        if (seen.has(key)) continue;
        seen.add(key);
        scanned++;
        findings.push(...scanBlob(repoRoot, key, rel, localPatterns));
      }
      const commits = runGit(repoRoot, ["rev-list", localSha, "--not", "--remotes"], {
        encoding: "utf8",
      })
        .split(/\r?\n/)
        .filter(Boolean);
      for (const sha of commits) {
        findings.push(...(await scanCommitDiffAddedLines(repoRoot, sha, localPatterns)));
      }
    } else {
      const commits = runGit(repoRoot, ["rev-list", `${remoteSha}..${localSha}`], {
        encoding: "utf8",
      })
        .split(/\r?\n/)
        .filter(Boolean);
      for (const sha of commits) {
        const changedFiles = splitNull(
          runGit(repoRoot, ["diff-tree", "--no-commit-id", "--name-only", "--diff-filter=ACMR", "-r", "-z", sha]),
        );
        for (const rel of changedFiles) {
          const key = `${sha}:${rel}`;
          if (seen.has(key)) continue;
          seen.add(key);
          scanned++;
          findings.push(...scanBlob(repoRoot, key, rel, localPatterns));
        }
        findings.push(...(await scanCommitDiffAddedLines(repoRoot, sha, localPatterns)));
      }
    }
  }

  // Deduplicate identical file/line/rule hits across blob + diff passes.
  const deduped = [];
  const hitKeys = new Set();
  for (const f of findings) {
    const cleanFile = f.file.replace(/^[0-9a-f]{8}:/, "");
    const k = `${cleanFile}:${f.line}:${f.rule}`;
    if (hitKeys.has(k)) continue;
    hitKeys.add(k);
    deduped.push(f);
  }
  return { scanned, findings: deduped };
}

function readStdin() {
  return fs.readFileSync(0, "utf8");
}

async function main() {
  const args = process.argv.slice(2);
  const repoRoot = getRepoRoot();
  const localPatterns = loadLocalDenyPatterns(repoRoot);

  let result;
  if (args.includes("--all")) {
    result = scanAllTracked(repoRoot, localPatterns);
  } else if (args.includes("--staged")) {
    result = scanStaged(repoRoot, localPatterns);
  } else {
    const stdinText = readStdin();
    result = await scanPrePush(repoRoot, stdinText, localPatterns);
  }

  if (result.findings.length > 0) {
    console.error(`[pre-push] Security check FAILED (${result.findings.length} issue(s) found):`);
    for (const f of result.findings) {
      const loc = f.line > 0 ? `${f.file}:${f.line}` : f.file;
      console.error(`  [BLOCKED] ${loc} (${f.rule})`);
    }
    console.error("");
    console.error("Remove the sensitive file/value (never print or commit real secrets),");
    console.error(`or add "${ALLOW_MARKER}" on a verified synthetic test fixture line.`);
    process.exit(1);
  }

  console.log(`[pre-push] Security check passed (${result.scanned} files scanned, 0 issues).`);
}

if (import.meta.url === `file://${process.argv[1]}`) {
  await main();
}

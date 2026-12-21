import assert from "node:assert/strict";
import { test } from "node:test";
import { scanBuffer, scanPathRules, scanTextContent } from "./pre-push-security-check.mjs";

const rules = (findings) => findings.map((f) => f.rule);

test("blocks sensitive filenames and allows .env.example", () => {
  assert.ok(rules(scanPathRules(".env", 10)).includes("forbidden-env-file"));
  assert.ok(rules(scanPathRules("clients/web/.env.production", 10)).includes("forbidden-env-file"));
  assert.deepEqual(scanPathRules(".env.example", 10), []);
  assert.ok(rules(scanPathRules("certs/server.pem", 100)).includes("forbidden-key-or-cert"));
  assert.ok(rules(scanPathRules("keys/id_ed25519", 100)).includes("forbidden-key-or-cert"));
  assert.ok(rules(scanPathRules("data/state.sqlite", 100)).includes("forbidden-database-file"));
  assert.ok(rules(scanPathRules("config/rtc-web.json", 100)).includes("forbidden-private-json"));
  assert.ok(rules(scanPathRules("clients/macos/.build/T3Lite", 100)).includes("forbidden-build-artifact"));
  assert.ok(rules(scanPathRules("packages/tailcat/bin/t3-tailcat", 100)).includes("forbidden-build-artifact"));
  assert.ok(rules(scanPathRules(".githooks/local-deny-patterns.txt", 100)).includes("forbidden-build-artifact"));
});

test("blocks oversized files except vendored tarballs", () => {
  const big = 6 * 1024 * 1024;
  assert.ok(rules(scanPathRules("assets/huge.bin", big)).includes("oversized-file"));
  assert.deepEqual(scanPathRules("clients/mobile/deps/custom-pkg.tgz", big), []);
});

test("detects high-confidence secrets without embedding real tokens", () => {
  const privateKey = "-----BEGIN " + "OPENSSH PRIVATE KEY-----";
  const tailcatAddr = "tc" + "a1b2".repeat(12);
  const tailscaleKey = "tskey-" + "auth-" + "AbCdEf1234567890";
  const githubToken = "ghp_" + "A".repeat(36);
  const githubPat = "github_pat_" + "1".repeat(24);
  const awsKey = "AKIA" + "0123456789ABCDEF";
  const aiKey = "sk-proj-" + "x".repeat(24);
  const liveKey = "sk_live_" + "y".repeat(24);

  assert.ok(rules(scanTextContent("a.txt", privateKey)).includes("private-key-header"));
  assert.ok(rules(scanTextContent("a.txt", tailcatAddr)).includes("tailcat-capability"));
  assert.ok(rules(scanTextContent("a.txt", tailscaleKey)).includes("tailscale-key"));
  assert.ok(rules(scanTextContent("a.txt", githubToken)).includes("github-token"));
  assert.ok(rules(scanTextContent("a.txt", githubPat)).includes("github-pat"));
  assert.ok(rules(scanTextContent("a.txt", awsKey)).includes("aws-access-key"));
  assert.ok(rules(scanTextContent("a.txt", aiKey)).includes("openai-or-anthropic-key"));
  assert.ok(rules(scanTextContent("a.txt", liveKey)).includes("live-secret-key"));
});

test("detects hardcoded user home paths outside tests and allows placeholders", () => {
  const realPath = "/Users/" + "aliceperson/secret/project";
  assert.ok(rules(scanTextContent("scripts/build.sh", realPath)).includes("hardcoded-user-home-path"));
  assert.deepEqual(scanTextContent("scripts/build.test.mjs", realPath), []);
  assert.deepEqual(scanTextContent("README.md", "/Users/example/project"), []);
  assert.deepEqual(scanTextContent("scripts/install.sh", "/home/linuxbrew/.linuxbrew/bin"), []);
  assert.deepEqual(scanTextContent("README.md", "Authorization: Bearer <token>"), []);
});

test("honors security-check: allow and local deny patterns", () => {
  const privateKey = "-----BEGIN " + "OPENSSH PRIVATE KEY-----";
  assert.deepEqual(scanTextContent("test.py", `${privateKey}  # security-check: allow`), []);

  const localPatterns = [{ rule: "local-deny-pattern", regex: /internal\.secret\.example/ }];
  assert.ok(
    rules(scanTextContent("docs/guide.md", "https://internal.secret.example/app", localPatterns)).includes(
      "local-deny-pattern",
    ),
  );
  assert.deepEqual(
    scanBuffer("bin.dat", Buffer.from([0x00, 0x01, 0x02]), localPatterns),
    [],
  );
});

import readline from "node:readline";
import { githubService } from "./github-core.mjs";

const HANDLERS = {
  "github.status": (params) => githubService.getStatus(params || {}),
  "github.repos": (params) => githubService.listRepos(params || {}),
  "github.repo.add": (params) => githubService.addRepo(params || {}),
  "github.repo.remove": (params) => githubService.removeRepo(params || {}),
  "github.repo.meta": (params) => githubService.getRepoMeta(params || {}),
  "github.notifications.list": (params) => githubService.listNotifications(params || {}),
  "github.notifications.markRead": (params) => githubService.markNotificationRead(params || {}),
  "github.pr.list": (params) => githubService.listPrs(params || {}),
  "github.pr.get": (params) => githubService.getPr(params || {}),
  "github.pr.diff": (params) => githubService.getPrDiff(params || {}),
  "github.pr.checks": (params) => githubService.getPrChecks(params || {}),
  "github.pr.create": (params) => githubService.createPr(params || {}),
  "github.pr.comment": (params) => githubService.commentPr(params || {}),
  "github.pr.review": (params) => githubService.reviewPr(params || {}),
  "github.pr.merge": (params) => githubService.mergePr(params || {}),
  "github.pr.setState": (params) => githubService.setPrState(params || {}),
  "github.pr.checkout": (params) => githubService.checkoutPr(params || {}),
  "github.issue.list": (params) => githubService.listIssues(params || {}),
  "github.issue.get": (params) => githubService.getIssue(params || {}),
  "github.issue.create": (params) => githubService.createIssue(params || {}),
  "github.issue.comment": (params) => githubService.commentIssue(params || {}),
  "github.issue.setState": (params) => githubService.setIssueState(params || {}),
  "github.issue.editLabels": (params) => githubService.editIssueLabels(params || {}),
};

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });

rl.on("line", (line) => {
  const trimmed = line.trim();
  if (!trimmed) return;
  let req;
  try {
    req = JSON.parse(trimmed);
  } catch {
    return;
  }
  const hasId = req && Object.prototype.hasOwnProperty.call(req, "id");
  const handler = req && typeof req.method === "string" ? HANDLERS[req.method] : null;
  if (!handler) {
    if (hasId) {
      process.stdout.write(
        JSON.stringify({
          jsonrpc: "2.0",
          id: req.id,
          error: { code: -32601, message: `Unknown method: ${req?.method}` },
        }) + "\n",
      );
    }
    return;
  }
  Promise.resolve()
    .then(() => handler(req.params))
    .then((result) => {
      if (hasId) {
        process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: req.id, result }) + "\n");
      }
    })
    .catch((err) => {
      if (hasId) {
        process.stdout.write(
          JSON.stringify({
            jsonrpc: "2.0",
            id: req.id,
            error: { code: -32000, message: err instanceof Error ? err.message : String(err) },
          }) + "\n",
        );
      }
    });
});

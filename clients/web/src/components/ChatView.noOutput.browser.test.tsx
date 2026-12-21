import { createMemoryHistory } from "@tanstack/react-router";
import { scopeThreadRef } from "@t3tools/client-runtime/environment";
import { NodeId, RunAttemptId, ProviderTurnId, ProviderThreadId } from "@t3tools/contracts";
import { DEFAULT_CLIENT_SETTINGS } from "@t3tools/contracts/settings";
import type * as Context from "effect/Context";
import { expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { AppRoot } from "~/AppRoot";
import "~/components/ChatView";
import { __setClientSettingsForTests } from "~/hooks/useSettings";
import { getRouter } from "~/router";
import { appAtomRegistry } from "~/rpc/atomRegistry";
import { environmentThreadDetails } from "~/state/threads";
import {
  ENVIRONMENT_ID,
  installFakeEnvironment,
  threadWithHistory,
  type FakeDriver,
  type FakeThread,
} from "../../test/fakeEnvironment";
import { render } from "../../test/render";

// The socket is the only fake layer; see test/appScenarios.renders.tsx.
vi.mock("../../../../packages/client-runtime/src/connection/driver.ts", async (importOriginal) => {
  const [actual, { fakeDriver }, Layer] = await Promise.all([
    importOriginal<{ readonly ConnectionDriver: Context.Key<unknown, FakeDriver> }>(),
    import("../../test/fakeEnvironment"),
    import("effect/Layer"),
  ]);
  return { ...actual, layer: Layer.succeed(actual.ConnectionDriver, fakeDriver) };
});

it.each([
  "empty",
  "partial",
  "syncing",
  "tool",
  "assistant",
  "system",
  "failed",
  "interrupted",
  "cancelled",
] as const)("only reports missing output for a confirmed empty user turn (%s)", async (mode) => {
  const base = threadWithHistory(`output-${mode}`, 1);
  const rootNodeId = NodeId.make("root");
  const activeAttemptId = RunAttemptId.make("attempt");
  const providerTurnId = ProviderTurnId.make("turn");
  const providerThreadId = ProviderThreadId.make("provider-thread");
  const run = {
    ...base.runs[0]!,
    rootNodeId,
    activeAttemptId,
    providerThreadId,
    status:
      mode === "failed" || mode === "interrupted" || mode === "cancelled"
        ? mode
        : ("completed" as const),
  };
  const item = base.items[0]!;
  if (item.type !== "user_message") throw new Error("Expected a user message");
  const { startedAt, completedAt, threadId, providerInstanceId } = run;
  const execution = { startedAt, completedAt, status: "completed", providerThreadId } as const;
  const root = {
    ...execution,
    id: rootNodeId,
    rootNodeId,
    threadId,
    runId: run.id,
    parentNodeId: null,
    kind: "root_turn",
    countsForRun: true,
    providerTurnId,
    nativeItemRef: null,
    runtimeRequestId: null,
    checkpointScopeId: null,
  } as const;
  const thread: FakeThread = {
    ...base,
    runs: [run],
    items: mode === "assistant" ? base.items : [item],
    hasMoreHistory: mode === "partial",
    syncing: mode === "syncing",
    execution: {
      messages: [
        {
          threadId,
          nodeId: null,
          createdAt: run.requestedAt,
          updatedAt: run.requestedAt,
          attachments: [],
          id: run.userMessageId,
          runId: run.id,
          role: "user",
          text: item.text,
          createdBy: mode === "system" ? "system" : "user",
          creationSource: "web",
          streaming: false,
        },
      ],
      attempts: [
        {
          ...execution,
          attemptOrdinal: 1,
          providerInstanceId,
          rootNodeId,
          id: activeAttemptId,
          runId: run.id,
          providerTurnId,
          reason: "initial",
        },
      ],
      providerTurns: [
        {
          ...execution,
          nodeId: rootNodeId,
          nativeTurnRef: null,
          ordinal: 1,
          id: providerTurnId,
          runAttemptId: activeAttemptId,
        },
      ],
      nodes:
        mode === "tool"
          ? [
              root,
              { ...root, id: NodeId.make("tool"), parentNodeId: rootNodeId, kind: "tool_call" },
            ]
          : [root],
    },
  };
  using _environment = installFakeEnvironment([thread]);
  __setClientSettingsForTests({
    ...DEFAULT_CLIENT_SETTINGS,
    onboardingCompletedAt: "2026-01-01T00:00:00.000Z",
  });
  const router = getRouter(
    createMemoryHistory({ initialEntries: [`/${ENVIRONMENT_ID}/${thread.id}`] }),
  );
  await router.load();
  await using _app = await render(<AppRoot router={router} />, { router: false });
  // Wait for the cold shell and thread snapshot before polling the subscription state.
  if (mode !== "syncing") await expect.element(page.getByText(item.text)).toBeVisible();
  const ref = scopeThreadRef(ENVIRONMENT_ID, thread.id);
  await expect
    .poll(() => appAtomRegistry.get(environmentThreadDetails.statusAtom(ref)))
    .toBe(mode === "syncing" ? "synchronizing" : "live");
  const notice = page.getByText("No output was received for this turn.");
  if (mode === "empty") await expect.element(notice).toBeVisible();
  else expect(notice.query()).toBeNull();
});

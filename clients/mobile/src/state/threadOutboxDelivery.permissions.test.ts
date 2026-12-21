import { installSendLogWriter } from "@t3tools/client-runtime/operations/sendLog";
import {
  AuthOrchestrationOperateScope,
  CommandId,
  EnvironmentId,
  MessageId,
  ProjectId,
  ProviderInstanceId,
  RunId,
  ThreadId,
} from "@t3tools/contracts";
import { attachmentUploadError } from "@t3tools/client-runtime/state/attachment-uploads";
import * as Effect from "effect/Effect";
import * as Option from "effect/Option";
import * as Cause from "effect/Cause";
import { AsyncResult, type Atom } from "effect/reactivity";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import {
  decodeQueuedThreadMessage,
  encodeQueuedThreadMessage,
  threadOutboxRetryDelayMs,
  type QueuedThreadMessage,
} from "./thread-outbox-model";

const state = vi.hoisted(() => ({
  draftText: "Keep this draft separate",
  cleanups: [] as Array<() => void>,
  delivery: null as {
    readonly drain: () => void;
    readonly dispose: () => void;
  } | null,
  write: vi.fn(async (_message: QueuedThreadMessage) => {}),
  detail: null as unknown as Atom.Writable<unknown>,
  alert: vi.fn<typeof import("../components/ui/Dialog").alert>(),
  start: vi.fn(),
  metadata: vi.fn(),
  runtime: vi.fn(),
  interaction: vi.fn(),
  prepare: vi.fn(),
  checkout: vi.fn(),
  // Delivery runs commands as Effects; tests steer them with the settled results the mocks return.
  command: (Effect: typeof import("effect/Effect"), settle: (input: unknown) => unknown) => ({
    label: "command",
    run: (_registry: unknown, input: unknown) =>
      Effect.promise(
        async () =>
          (await settle(input)) as
            | import("effect/reactivity").AsyncResult.Success<unknown>
            | import("effect/reactivity").AsyncResult.Failure<unknown, Error>,
      ).pipe(
        Effect.flatMap((result) =>
          result._tag === "Failure" ? Effect.failCause(result.cause) : Effect.succeed(result.value),
        ),
      ),
  }),
  modelUnavailable: vi.fn(() => false),
  familyMount: vi.fn(() => () => {}),
  threadShells: null as unknown as Atom.Writable<ReadonlyArray<unknown>>,
  manager: null as unknown as ReturnType<
    typeof import("./thread-outbox-manager").createThreadOutboxManager
  >,
  thread: {
    environmentId: "secondary",
    id: "thread",
    modelSelection: { instanceId: "codex", model: "gpt-5.4" },
    runtimeMode: "full-access",
    interactionMode: "default",
    session: null,
  },
  config: {
    shellThreadFamilies: false,
    providers: [{ instanceId: "codex", driver: "codex", models: [] }],
    environment: { capabilities: { fileAttachments: { maxUploadBytes: 1024 } } },
  },
}));
vi.mock("../components/ui/Dialog", () => ({ alert: state.alert }));
vi.mock("react-native", () => ({ Alert: { alert: vi.fn() } }));
vi.mock("./session", async () => {
  const { Atom } = await import("effect/reactivity");
  const { appAtomRegistry } = await import("./atom-registry");
  // A session's state is reduced to whether it grants the operate scope.
  const sessionStateAtom = Atom.family((_id: string) => Atom.make(false).pipe(Atom.keepAlive));
  const sessionHasScope = (granted: boolean, scope: string) =>
    granted && scope === AuthOrchestrationOperateScope;
  return {
    environmentSession: { sessionStateAtom },
    sessionHasScope,
    readEnvironmentScope: (environmentId: string, scope: string) =>
      sessionHasScope(appAtomRegistry.get(sessionStateAtom(environmentId)), scope),
  };
});
vi.mock("./projects", async () => {
  const { Atom } = await import("effect/reactivity");
  return { environmentProjects: { projectsAtom: Atom.make([]) } };
});
vi.mock("./workspace", async () => {
  const { Atom } = await import("effect/reactivity");
  return {
    workspaceConnections: {
      environmentsAtom: Atom.make([
        { environmentId: "secondary", environmentLabel: "Office", connectionState: "connected" },
      ]),
    },
  };
});
vi.mock("./server", async () => {
  const { Atom } = await import("effect/reactivity");
  return {
    serverEnvironment: { configValueAtom: Atom.family((_id: string) => Atom.make(state.config)) },
    environmentServerConfigsAtom: Atom.make(new Map([["secondary", state.config]])),
  };
});
vi.mock("./threads", async () => {
  const { Atom, AsyncResult } = await import("effect/reactivity");
  const Effect = await import("effect/Effect");
  state.detail = Atom.make<unknown>(null).pipe(Atom.keepAlive);
  state.threadShells = Atom.make<ReadonlyArray<unknown>>([state.thread]).pipe(Atom.keepAlive);
  return {
    threadEnvironment: {
      startTurn: state.command(Effect, state.start),
      updateMetadata: state.command(Effect, state.metadata),
      setRuntimeMode: state.command(Effect, state.runtime),
      setInteractionMode: state.command(Effect, state.interaction),
    },
    environmentThreadShells: { threadShellsAtom: state.threadShells },
    threadFamilies: {
      mount: state.familyMount,
      familyAtom: () => Atom.make(AsyncResult.success({})),
      refresh: vi.fn(),
    },
    environmentThreadDetails: { stateAtom: () => state.detail },
  };
});
vi.mock("./git", async () => ({
  gitEnvironment: {
    preparePullRequestThread: state.command(await import("effect/Effect"), state.checkout),
  },
}));
vi.mock("../lib/modelOptions", () => ({ isModelSelectionUnavailable: state.modelUnavailable }));
vi.mock("../lib/uuid", () => ({ uuidv4: () => "uuid", randomHex: () => "abcd" }));
vi.mock("../lib/attachmentUpload", () => ({ prepareTurnAttachments: state.prepare }));
vi.mock("./composer-attachment-uploads", () => ({ uploadComposerAttachmentShared: vi.fn() }));
vi.mock("./thread-outbox", async () => {
  const { createThreadOutboxManager } = await import("./thread-outbox-manager");
  const { appAtomRegistry } = await import("./atom-registry");
  state.manager = createThreadOutboxManager({
    registry: appAtomRegistry,
    storage: {
      load: async () => ({ messages: [], errors: [] }),
      write: state.write,
      remove: async () => {},
    },
  });
  return {
    threadOutboxManager: state.manager,
    threadOutboxRevision: (id: MessageId) => state.manager.revisionOf(id),
    confirmThreadOutboxMessageQueued: (message: QueuedThreadMessage) =>
      state.manager.confirmQueued(message),
    updateThreadOutboxMessage: (message: QueuedThreadMessage, revision?: number) =>
      state.manager.update(message, revision),
  };
});
vi.mock("./thread-outbox-removal", () => ({
  removeThreadOutboxMessage: async (message: QueuedThreadMessage, revision?: number) =>
    (await state.manager.remove(message, revision)) !== null,
}));
vi.mock("./use-thread-outbox", async () => {
  const { Atom } = await import("effect/reactivity");
  return {
    editingQueuedMessageIdsAtom: Atom.make({}).pipe(Atom.keepAlive),
    dispatchingQueuedMessageIdsAtom: Atom.make<Readonly<Record<MessageId, true>>>({}).pipe(
      Atom.keepAlive,
    ),
    retryingQueuedMessageIdsAtom: Atom.make({}).pipe(Atom.keepAlive),
    threadOutboxShellStatusesAtom: Atom.make(new Map([["secondary", "live"]])),
  };
});
vi.mock("./use-composer-drafts", async () => {
  const { Atom } = await import("effect/reactivity");
  return {
    composerDraftsAtom: Atom.make({}),
    removeDeliveredCloudQueuedMessage: async () => {},
    appendComposerDraftAttachments: vi.fn(),
    flushComposerDrafts: vi.fn(async () => {}),
    getComposerDraftSnapshot: vi.fn(() => ({ text: state.draftText, attachments: [] })),
    mergeComposerDraftContent: vi.fn(async (_key: string, input: { text: string }) => {
      state.draftText += `\n${input.text}`;
    }),
    replaceComposerDraftAttachments: vi.fn(),
    setFreshSessionPending: vi.fn(),
    undoComposerDraftMerge: vi.fn(),
    updateComposerDraftSettings: vi.fn(),
    waitForComposerDraftsLoaded: vi.fn(async () => {}),
  };
});

import { acknowledgedThreadMessagesAtom } from "./acknowledged-thread-messages";
import { appAtomRegistry } from "./atom-registry";
import { mergeComposerDraftContent, updateComposerDraftSettings } from "./use-composer-drafts";
import { pendingThreadCreationOutcomesAtom } from "./pending-thread-creation";
import { environmentSession } from "./session";
import { dispatchingQueuedMessageIdsAtom, editingQueuedMessageIdsAtom } from "./use-thread-outbox";

const sendingMessageIds = () => Object.keys(appAtomRegistry.get(dispatchingQueuedMessageIdsAtom));
import { createThreadOutboxDelivery } from "./threadOutboxDelivery";
import { threadComposerErrorsAtom } from "./thread-composer-error";
import { workspaceConnections } from "./workspace";

const message = (overrides: Partial<QueuedThreadMessage> = {}): QueuedThreadMessage => ({
  environmentId: EnvironmentId.make("secondary"),
  threadId: ThreadId.make("thread"),
  commandId: CommandId.make("command"),
  messageId: MessageId.make("message"),
  text: "Keep this queued",
  attachments: [],
  createdAt: "2026-09-05T00:00:00.000Z",
  ...overrides,
});
const remaining = () =>
  Object.values(appAtomRegistry.get(state.manager.queuedMessagesByThreadKeyAtom)).flat();

function setOperateGrant(environmentId: string, granted: boolean): void {
  // The mocked session atom holds the grant itself (see the ./session mock).
  const sessionAtom = environmentSession.sessionStateAtom(EnvironmentId.make(environmentId));
  appAtomRegistry.set(sessionAtom as unknown as Atom.Writable<boolean>, granted);
}

function runDrain() {
  const settled = Promise.withResolvers<void>();
  const release = appAtomRegistry.subscribe(dispatchingQueuedMessageIdsAtom, (ids) => {
    if (Object.keys(ids).length === 0) settled.resolve();
  });
  startDelivery();
  return settled.promise.finally(release);
}

/** Starts the service once per test; later calls run another drain pass. */
function startDelivery(): void {
  if (state.delivery !== null) {
    state.delivery.drain();
    return;
  }
  const delivery = createThreadOutboxDelivery();
  state.delivery = delivery;
  state.cleanups.push(() => {
    delivery.dispose();
    state.delivery = null;
  });
}

beforeEach(() => {
  setOperateGrant("primary", true);
  setOperateGrant("secondary", false);
  state.draftText = "Keep this draft separate";
  appAtomRegistry.set(threadComposerErrorsAtom, {});
  state.alert.mockReset();
  state.write.mockReset();
  appAtomRegistry.set(state.detail, { status: "synchronizing", data: Option.none() });
  state.config.shellThreadFamilies = false;
  state.modelUnavailable.mockReset().mockReturnValue(false);
  state.familyMount.mockReset().mockReturnValue(() => {});
  appAtomRegistry.set(state.threadShells, [state.thread]);
  appAtomRegistry.set(state.manager.queuedMessagesByThreadKeyAtom, {});
  appAtomRegistry.set(dispatchingQueuedMessageIdsAtom, {});
  appAtomRegistry.set(editingQueuedMessageIdsAtom, {});
  for (const command of [
    state.start,
    state.metadata,
    state.runtime,
    state.interaction,
    state.checkout,
  ]) {
    command.mockReset().mockResolvedValue(AsyncResult.success(undefined));
  }
  state.start.mockResolvedValue(AsyncResult.success({}));
  state.prepare.mockReset().mockImplementation(({ attachments }) =>
    Effect.succeed({
      status: "ready",
      attachments: [],
      draftAttachments: attachments,
      pendingAttachmentIds: [],
    }),
  );
});

describe("legacy task recovery", () => {
  it.each(["local", "worktree"] as const)(
    "restores a %s branch without a directory instead of dispatching to the root",
    async (workspaceMode) => {
      setOperateGrant("secondary", true);
      const queued = message({
        threadId: ThreadId.make("legacy-thread"),
        restoreToDraft: false,
        modelSelection: { instanceId: ProviderInstanceId.make("codex"), model: "gpt-5.4" },
        creation: {
          projectId: ProjectId.make("project"),
          projectCwd: "/repo",
          workspaceMode,
          branch: "feature",
          worktreePath: null,
        },
      });
      await state.manager.enqueue(queued);
      await runDrain();
      expect(state.start).not.toHaveBeenCalled();
      expect(state.checkout).not.toHaveBeenCalled();
      expect(state.draftText).toContain(queued.text);
      expect(updateComposerDraftSettings).toHaveBeenCalledWith(
        expect.any(String),
        expect.objectContaining({
          workspaceSelection: expect.objectContaining({
            mode: workspaceMode,
            branch: "feature",
            worktreePath: null,
          }),
        }),
      );
      expect(remaining()).toEqual([]);
    },
  );

  it("delivers a saved local checkout to its exact directory without switching branches", async () => {
    setOperateGrant("secondary", true);
    const worktreePath = "/existing-checkout/subfolder";
    const queued = message({
      threadId: ThreadId.make("local-thread"),
      modelSelection: { instanceId: ProviderInstanceId.make("codex"), model: "gpt-5.4" },
      creation: {
        projectId: ProjectId.make("project"),
        projectCwd: "/repo",
        workspaceMode: "local",
        branch: "feature",
        worktreePath,
      },
    });
    await state.manager.enqueue(queued);
    await runDrain();
    expect(state.checkout).not.toHaveBeenCalled();
    expect(state.start).toHaveBeenCalledOnce();
    expect(state.start.mock.calls[0]![0].input.bootstrap).toMatchObject({
      createThread: { projectId: "project", branch: null, worktreePath },
    });
    expect(remaining()).toEqual([]);
  });

  const queuedPullRequest = () =>
    message({
      threadId: ThreadId.make("new-pr-thread"),
      modelSelection: { instanceId: ProviderInstanceId.make("codex"), model: "gpt-5.4" },
      creation: {
        projectId: ProjectId.make("project"),
        projectCwd: "/repo",
        workspaceMode: "worktree",
        branch: "fork/feature",
        worktreePath: null,
        pullRequestReference: "https://github.com/acme/repo/pull/123",
      },
    });
  it("restores a legacy PR task before preparing attachments and never automatically retries", async () => {
    setOperateGrant("secondary", true);
    const queued = {
      ...queuedPullRequest(),
      attachments: [
        {
          id: "photo",
          type: "image" as const,
          name: "photo.png",
          mimeType: "image/png",
          sizeBytes: 3,
          fileUri: "file:///photo.png",
          previewUri: "file:///photo.png",
        },
      ],
    };
    await state.manager.enqueue(queued);
    await runDrain();
    startDelivery();
    expect(state.prepare).not.toHaveBeenCalled();
    expect(state.checkout).not.toHaveBeenCalled();
    expect(state.start).not.toHaveBeenCalled();
    expect(remaining()).toEqual([]);
    expect(mergeComposerDraftContent).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({
        text: queued.text,
        attachments: queued.attachments,
      }),
    );
    expect(updateComposerDraftSettings).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({
        workspaceSelection: expect.objectContaining({
          pullRequestReference: queued.creation?.pullRequestReference,
          branch: "fork/feature",
        }),
      }),
    );
    expect(Object.values(appAtomRegistry.get(pendingThreadCreationOutcomesAtom))).toContainEqual({
      kind: "failed",
      message: queued,
      reason: expect.stringContaining("Choose a different project"),
    });
  });

  it("keeps the source through edits and explicit retry without a confirmed thread", async () => {
    setOperateGrant("secondary", true);
    const queued = { ...queuedPullRequest(), deliveryUncertain: true };
    await state.manager.enqueue(queued);
    await state.manager.update({ ...queued, text: "Updated instructions" });
    await promptAfter(startDelivery);
    await deliveryAfter(() => state.alert.mock.calls[0]![2]![2]!.onPress!());
    expect(state.start).not.toHaveBeenCalled();
    expect(state.draftText).toContain("Updated instructions");
    expect(remaining()).toEqual([]);
  });

  it("leaves the original queue untouched until the target grants operation access", async () => {
    const queued = queuedPullRequest();
    await state.manager.enqueue(queued);
    startDelivery();
    expect(remaining()).toEqual([queued]);
    expect(state.draftText).toBe("Keep this draft separate");
    await deliveryAfter(() => setOperateGrant("secondary", true));
    expect(state.start).not.toHaveBeenCalled();
    expect(state.draftText).toContain(queued.text);
    expect(remaining()).toEqual([]);
  });

  it("keeps an unconfirmed PR source out of a matching thread's ordinary composer", async () => {
    const queued = { ...queuedPullRequest(), restoreToDraft: false };
    await state.manager.enqueue(queued);
    appAtomRegistry.set(state.threadShells, [{ ...state.thread, id: queued.threadId }]);
    startDelivery();
    expect(remaining()).toEqual([queued]);
    await deliveryAfter(() => setOperateGrant("secondary", true));
    expect(state.start).not.toHaveBeenCalled();
    expect(state.draftText).toContain(queued.text);
    expect(updateComposerDraftSettings).toHaveBeenLastCalledWith(
      expect.any(String),
      expect.objectContaining({
        workspaceSelection: expect.objectContaining({
          pullRequestReference: queued.creation?.pullRequestReference,
        }),
      }),
    );
    expect(remaining()).toEqual([]);
  });

  it("settles a previously accepted PR launch from its receipt without restoring or resending", async () => {
    setOperateGrant("secondary", true);
    const queued = { ...queuedPullRequest(), deliveryUncertain: true };
    await state.manager.enqueue(queued);
    appAtomRegistry.set(state.threadShells, [{ ...state.thread, id: queued.threadId }]);
    appAtomRegistry.set(state.detail, {
      status: "live",
      data: Option.some({ messages: [{ id: queued.messageId }] }),
    });
    await runDrain();
    expect(state.alert).not.toHaveBeenCalled();
    expect(state.start).not.toHaveBeenCalled();
    expect(state.draftText).toBe("Keep this draft separate");
    expect(remaining()).toEqual([]);
  });
});
afterEach(() => {
  state.cleanups.splice(0).forEach((cleanup) => cleanup());
});

describe("queued task operation access", () => {
  it("parks a connected read-only target, then delivers its unchanged queue after a grant", async () => {
    const queued = message();
    await state.manager.enqueue(queued);
    startDelivery();
    expect(state.start).not.toHaveBeenCalled();
    expect(state.prepare).not.toHaveBeenCalled();
    expect(remaining()).toEqual([queued]);
    setOperateGrant("secondary", true);
    await runDrain();
    expect(state.start).toHaveBeenCalledOnce();
    expect(remaining()).toEqual([]);
  });

  it("backs off instead of redelivering at once when a delivery hits a defect", async () => {
    setOperateGrant("secondary", true);
    const queued = message();
    await state.manager.enqueue(queued);
    // Awaited steps catch their own failures, so a defect in the delivery's own code is what
    // rejects a delivery.
    state.modelUnavailable.mockImplementationOnce(() => {
      throw new TypeError("Cannot read properties of undefined");
    });
    await runDrain();
    expect(state.modelUnavailable).toHaveBeenCalledOnce();
    expect(state.prepare).not.toHaveBeenCalled();
    expect(state.start).not.toHaveBeenCalled();
    expect(sendingMessageIds()).toEqual([]);
    expect(remaining()).toEqual([queued]);
  });

  it("starts one delivery when mounting a thread family changes the rows mid-pass", async () => {
    setOperateGrant("secondary", true);
    state.config.shellThreadFamilies = true;
    const subAgentThread = { ...state.thread, id: "sub-agent" };
    // A cached family merges its rows into the shell list as soon as it is mounted.
    state.familyMount.mockImplementationOnce(() => {
      appAtomRegistry.set(state.threadShells, [state.thread, subAgentThread]);
      return () => {};
    });
    const queued = message({ threadId: ThreadId.make("sub-agent") });
    startDelivery();
    appAtomRegistry.set(editingQueuedMessageIdsAtom, { [queued.messageId]: true });
    await state.manager.enqueue(queued);
    const delivered = Promise.withResolvers<void>();
    const release = appAtomRegistry.subscribe(dispatchingQueuedMessageIdsAtom, (ids) => {
      if (Object.keys(ids).length === 0) delivered.resolve();
    });
    // Ending the edit wakes the thread through a registry notification, the path on which the
    // mount's synchronous row change wakes it again while it is deciding.
    appAtomRegistry.set(editingQueuedMessageIdsAtom, {});
    await delivered.promise.finally(release);
    expect(state.familyMount).toHaveBeenCalledOnce();
    // One fiber took the message: a second would have prepared it again.
    expect(state.prepare).toHaveBeenCalledOnce();
    expect(state.start).toHaveBeenCalledOnce();
    expect(remaining()).toEqual([]);
  });

  it("stops the remaining settings and turn commands when an earlier update loses access", async () => {
    setOperateGrant("secondary", true);
    const queued = message({
      modelSelection: { instanceId: ProviderInstanceId.make("codex"), model: "different-model" },
      runtimeMode: "approval-required",
      interactionMode: "plan",
    });
    await state.manager.enqueue(queued);
    state.runtime.mockImplementationOnce(async () => {
      setOperateGrant("secondary", false);
      return AsyncResult.success(undefined);
    });
    await runDrain();
    expect(state.runtime).toHaveBeenCalledOnce();
    expect(state.interaction).not.toHaveBeenCalled();
    expect(state.prepare).not.toHaveBeenCalled();
    expect(state.start).not.toHaveBeenCalled();
    expect(remaining()).toEqual([queued]);
  });

  it.each([
    { isCreation: false, accepted: false },
    { isCreation: true, accepted: true },
  ])(
    "preserves a rejected queue but removes an accepted turn after access loss (new task: $isCreation, accepted: $accepted)",
    async ({ isCreation, accepted }) => {
      setOperateGrant("secondary", true);
      const queued = message(
        isCreation
          ? {
              threadId: ThreadId.make("new-thread"),
              modelSelection: { instanceId: ProviderInstanceId.make("codex"), model: "gpt-5.4" },
              creation: {
                projectId: ProjectId.make("project"),
                projectCwd: "/repo",
                workspaceMode: "local",
                branch: null,
                worktreePath: null,
              },
            }
          : {},
      );
      await state.manager.enqueue(queued);
      const started = Promise.withResolvers<void>();
      const delivery =
        Promise.withResolvers<AsyncResult.AsyncResult<{ readonly sequence?: number }, Error>>();
      state.start.mockImplementationOnce(() => {
        started.resolve();
        return delivery.promise;
      });
      const drained = runDrain();
      await started.promise;
      setOperateGrant("secondary", false);
      delivery.resolve(
        accepted
          ? AsyncResult.success({})
          : AsyncResult.failure(Cause.fail(new Error("This connection cannot control this task."))),
      );
      await drained;

      expect(remaining()).toEqual(accepted ? [] : [queued]);
      expect(state.draftText).toBe("Keep this draft separate");
      if (!accepted) {
        setOperateGrant("secondary", true);
        await runDrain();
        expect(state.start).toHaveBeenCalledTimes(2);
        expect(remaining()).toEqual([]);
        expect(state.draftText).toBe("Keep this draft separate");
      }
    },
  );

  it.each([
    { isCreation: false, uploadFails: false },
    { isCreation: true, uploadFails: false },
    { isCreation: false, uploadFails: true },
    { isCreation: true, uploadFails: true },
  ])(
    "keeps the message queued after upload revocation (new task: $isCreation, upload fails: $uploadFails)",
    async ({ isCreation, uploadFails }) => {
      setOperateGrant("secondary", true);
      const queued = message(
        isCreation
          ? {
              threadId: ThreadId.make("new-thread"),
              modelSelection: { instanceId: ProviderInstanceId.make("codex"), model: "gpt-5.4" },
              creation: {
                projectId: ProjectId.make("project"),
                projectCwd: "/repo",
                workspaceMode: "local",
                branch: null,
                worktreePath: null,
              },
            }
          : {},
      );
      await state.manager.enqueue(queued);
      state.prepare.mockImplementationOnce(({ attachments }) =>
        Effect.suspend(() => {
          setOperateGrant("secondary", false);
          return uploadFails
            ? Effect.fail(
                attachmentUploadError(new Error("This connection cannot upload attachments.")),
              )
            : Effect.succeed({
                status: "ready",
                attachments: [],
                draftAttachments: attachments,
                pendingAttachmentIds: [],
              });
        }),
      );
      await runDrain();
      expect(state.prepare).toHaveBeenCalledOnce();
      expect(state.start).not.toHaveBeenCalled();
      expect(remaining()).toEqual([queued]);
    },
  );
});

async function promptAfter(change: () => void) {
  const shown = Promise.withResolvers<void>();
  state.alert.mockImplementationOnce(() => shown.resolve());
  change();
  await shown.promise;
}

describe("queued task whose launch reply is lost", () => {
  const queuedTask = (creation: Partial<NonNullable<QueuedThreadMessage["creation"]>> = {}) =>
    message({
      threadId: ThreadId.make("new-thread"),
      text: "My dictated idea",
      modelSelection: { instanceId: ProviderInstanceId.make("codex"), model: "gpt-5.4" },
      creation: {
        projectId: ProjectId.make("project"),
        projectCwd: "/repo",
        workspaceMode: "local",
        branch: null,
        worktreePath: null,
        ...creation,
      },
    });

  const created = { ...state.thread, id: "new-thread" };
  const live = (messages: ReadonlyArray<{ id: string }>) =>
    appAtomRegistry.set(state.detail, { status: "live", data: Option.some({ messages }) });

  async function loseLaunchReply(queued = queuedTask()) {
    setOperateGrant("secondary", true);
    await state.manager.enqueue(queued);
    state.start.mockImplementationOnce(async () => {
      expect(state.write.mock.calls.at(-1)?.[0]).toEqual({
        ...queued,
        deliveryUncertain: true,
      });
      appAtomRegistry.set(state.threadShells, [state.thread, created]);
      return AsyncResult.failure(Cause.fail(new Error("Socket is not connected")));
    });
    await runDrain();
    expect(state.alert).not.toHaveBeenCalled();
    expect(remaining()).toEqual([{ ...queued, deliveryUncertain: true }]);
  }

  it("reconciles an accepted launch after restart without sending or merging its draft", async () => {
    await loseLaunchReply();
    state.cleanups.splice(0).forEach((cleanup) => cleanup());
    const saved = decodeQueuedThreadMessage(
      encodeQueuedThreadMessage(state.write.mock.calls.at(-1)![0]),
    );
    appAtomRegistry.set(state.manager.queuedMessagesByThreadKeyAtom, {});
    await state.manager.enqueue(saved);
    live([{ id: saved.messageId }]);
    await runDrain();
    expect(state.start).toHaveBeenCalledOnce();
    expect(state.draftText).toBe("Keep this draft separate");
    expect(remaining()).toEqual([]);
  });

  it("retries only the missing message after bootstrap and only on explicit confirmation", async () => {
    const stages: string[] = [];
    state.cleanups.push(
      installSendLogWriter(({ stage }) => {
        stages.push(stage);
      }),
    );
    await loseLaunchReply();
    await promptAfter(() => live([]));
    expect(state.start).toHaveBeenCalledOnce();
    expect(state.alert).toHaveBeenCalledOnce();
    expect(state.draftText).toBe("Keep this draft separate");
    await deliveryAfter(() => state.alert.mock.calls[0]![2]![2]!.onPress!());
    const [first, retry] = state.start.mock.calls.map(([call]) => call.input);
    expect(retry.bootstrap).toBeUndefined();
    expect(retry.commandId).toBe(first.commandId);
    expect(retry.message.messageId).toBe(first.message.messageId);
    expect(remaining()).toEqual([]);
    expect(stages).toEqual(["intent", "queued", "retry"]);
  });

  it("never reboots a pull request task whose thread already exists", async () => {
    setOperateGrant("secondary", true);
    await state.manager.enqueue({
      ...queuedTask({
        workspaceMode: "worktree",
        branch: "fork/feature",
        pullRequestReference: "https://github.com/acme/repo/pull/123",
      }),
      deliveryUncertain: true,
    });
    appAtomRegistry.set(state.threadShells, [state.thread, created]);
    live([]);
    await promptAfter(startDelivery);
    state.checkout.mockClear();
    await deliveryAfter(() => state.alert.mock.calls[0]![2]![2]!.onPress!());
    expect(state.checkout).not.toHaveBeenCalled();
    expect(state.start).toHaveBeenCalledOnce();
    expect(state.start.mock.calls[0]![0].input.bootstrap).toBeUndefined();
    expect(remaining()).toEqual([]);
  });

  it("holds an uncertain launch while access is missing and accepts its echo after a grant", async () => {
    await loseLaunchReply();
    setOperateGrant("secondary", false);
    live([{ id: queuedTask().messageId }]);
    expect(remaining()).toHaveLength(1);
    await deliveryAfter(() => setOperateGrant("secondary", true));
    expect(state.start).toHaveBeenCalledOnce();
    expect(remaining()).toEqual([]);
  });

  it("hands back a task edited while its launch was in flight", async () => {
    const queued = queuedTask();
    setOperateGrant("secondary", true);
    await state.manager.enqueue(queued);
    state.start.mockImplementationOnce(async () => {
      await state.manager.update({ ...queued, text: "Edited idea" });
      appAtomRegistry.set(state.threadShells, [state.thread, created]);
      return AsyncResult.failure(Cause.fail(new Error("Socket is not connected")));
    });
    const removed = Promise.withResolvers<void>();
    const release = appAtomRegistry.subscribe(state.manager.queuedMessagesByThreadKeyAtom, () => {
      if (remaining().length === 0) removed.resolve();
    });
    startDelivery();
    await removed.promise.finally(release);
    expect(state.draftText).toBe("Keep this draft separate\nEdited idea");
    expect(state.start).toHaveBeenCalledOnce();
  });

  it("keeps a missing launch available for manual recovery after restart", async () => {
    setOperateGrant("secondary", true);
    await state.manager.enqueue({ ...queuedTask(), deliveryUncertain: true });
    startDelivery();
    expect(state.start).not.toHaveBeenCalled();
    expect(state.alert).toHaveBeenCalledOnce();
    await deliveryAfter(() => state.alert.mock.calls[0]![2]![1]!.onPress?.());
    expect(state.draftText).toContain(queuedTask().text);
    expect(remaining()).toEqual([]);
  });

  it("dismissal leaves the payload queued and private until its late echo arrives", async () => {
    await loseLaunchReply();
    await promptAfter(() => live([]));
    const [, copy, , options] = state.alert.mock.calls[0]!;
    expect(copy).toContain("unconfirmed");
    expect(copy).toContain("Office");
    expect(copy).not.toContain(queuedTask().text);
    options?.onDismiss?.();
    expect(remaining()).toHaveLength(1);
    expect(state.draftText).toBe("Keep this draft separate");
    await deliveryAfter(() => live([{ id: queuedTask().messageId }]));
    expect(remaining()).toEqual([]);
    expect(state.start).toHaveBeenCalledOnce();
  });

  it("ignores a stale retry when a late echo has already settled the launch", async () => {
    const stages: string[] = [];
    state.cleanups.push(
      installSendLogWriter(({ stage }) => {
        stages.push(stage);
      }),
    );
    await loseLaunchReply();
    await promptAfter(() => live([]));
    const retry = state.alert.mock.calls[0]![2]![2]!.onPress!;
    await deliveryAfter(() => live([{ id: queuedTask().messageId }]));
    retry();
    expect(remaining()).toEqual([]);
    expect(state.start).toHaveBeenCalledOnce();
    expect(stages).toEqual(["intent", "queued", "reconciled"]);
  });
});

it("persists the tapped steer target through outbox recovery and sends it only once", async () => {
  setOperateGrant("secondary", true);
  const queued = message({ dispatchMode: "steer", targetRunId: RunId.make("original") });
  const saved = decodeQueuedThreadMessage(encodeQueuedThreadMessage(queued));
  expect(saved).toEqual(queued);
  await state.manager.enqueue(saved);
  await runDrain();
  expect(state.start.mock.calls.map(([call]) => call.input)).toEqual([
    expect.objectContaining({
      commandId: "command",
      dispatchMode: "steer",
      targetRunId: "original",
      resendAfterSocketLoss: false,
    }),
  ]);
});

describe.each(["start", "steer"] as const)("existing thread %s delivery", (mode) => {
  const queued = message(
    mode === "steer" ? { dispatchMode: mode, targetRunId: RunId.make("original") } : {},
  );

  it("settles on the dispatch receipt while thread detail is still synchronizing", async () => {
    setOperateGrant("secondary", true);
    appAtomRegistry.set(acknowledgedThreadMessagesAtom, []);
    await state.manager.enqueue(queued);
    state.start.mockResolvedValueOnce(AsyncResult.success({ sequence: 42 }));
    await runDrain();
    expect(remaining()).toEqual([]);
    expect(appAtomRegistry.get(acknowledgedThreadMessagesAtom)).toMatchObject([
      { messageId: queued.messageId, sequence: 42 },
    ]);
    expect(state.start).toHaveBeenCalledOnce();
  });

  it("keeps a lost receipt recoverable and accepts a late echo after restart without replay", async () => {
    setOperateGrant("secondary", true);
    await state.manager.enqueue(queued);
    state.start.mockResolvedValueOnce(
      AsyncResult.failure(Cause.fail(new Error("Socket is not connected"))),
    );
    await runDrain();
    expect(state.start.mock.calls[0]![0].input).toMatchObject({
      dispatchMode: mode,
      resendAfterSocketLoss: false,
    });
    state.cleanups.splice(0).forEach((cleanup) => cleanup());
    const saved = decodeQueuedThreadMessage(
      encodeQueuedThreadMessage(state.write.mock.calls.at(-1)![0]),
    );
    expect(saved).toEqual({ ...queued, deliveryUncertain: true });
    expect(remaining()).toEqual([saved]);
    appAtomRegistry.set(state.manager.queuedMessagesByThreadKeyAtom, {});
    await state.manager.enqueue(saved);
    startDelivery();
    await deliveryAfter(() =>
      appAtomRegistry.set(state.detail, {
        status: "live",
        data: Option.some({ messages: [{ id: queued.messageId }] }),
      }),
    );
    expect(remaining()).toEqual([]);
    expect(state.start).toHaveBeenCalledOnce();
    expect(state.alert).not.toHaveBeenCalled();
  });
});

describe("compaction before a queued send", () => {
  const compactTurn = {
    commandId: "command:compact",
    message: {
      messageId: "message:compact",
      role: "user",
      text: "/compact",
      attachments: [],
      idleCompaction: "onReturn",
    },
    dispatchMode: "queue",
  };

  it("never replays compaction or the message after losing the response and restarting", async () => {
    setOperateGrant("secondary", true);
    const queued = message({
      compactBeforeSend: true,
      dispatchMode: "queue",
      attachments: [
        {
          id: "file",
          type: "file",
          name: "file.txt",
          mimeType: "text/plain",
          sizeBytes: 9,
          fileUri: "file:///documents/file.txt",
          uploadedAttachmentId: "upload",
          uploadEnvironmentId: EnvironmentId.make("secondary"),
        },
      ],
    });
    await state.manager.enqueue(queued);
    state.start
      .mockResolvedValueOnce(AsyncResult.success({}))
      .mockResolvedValueOnce(AsyncResult.failure(Cause.fail(new Error("Socket is not connected"))));
    await runDrain();
    expect(remaining()).toMatchObject([{ ...queued, deliveryUncertain: true }]);

    // Restart with only the saved record and a fresh live projection.
    state.cleanups.splice(0).forEach((cleanup) => cleanup());
    const saved = decodeQueuedThreadMessage(
      encodeQueuedThreadMessage(state.write.mock.calls.at(-1)![0]),
    );
    expect(saved).toEqual({ ...queued, deliveryUncertain: true });
    appAtomRegistry.set(state.manager.queuedMessagesByThreadKeyAtom, {});
    await state.manager.enqueue(saved);
    appAtomRegistry.set(state.detail, {
      status: "live",
      data: Option.some({ messages: [{ id: "message" }] }),
    });
    await runDrain();
    expect(state.start.mock.calls.map(([call]) => call.input)).toEqual([
      expect.objectContaining(compactTurn),
      expect.objectContaining({ commandId: "command", dispatchMode: "queue" }),
    ]);
    expect(remaining()).toEqual([]);
  });

  it("holds the message when its /compact cannot be sent", async () => {
    setOperateGrant("secondary", true);
    const queued = message({ compactBeforeSend: true, dispatchMode: "queue" });
    await state.manager.enqueue(queued);
    state.start.mockResolvedValueOnce(
      AsyncResult.failure(Cause.fail(new Error("Socket is not connected"))),
    );
    await runDrain();
    expect(state.start).toHaveBeenCalledOnce();
    expect(state.start.mock.calls[0]?.[0].input).toMatchObject(compactTurn);
    expect(remaining()).toMatchObject([{ ...queued, deliveryUncertain: true }]);
  });
});

/** Runs `change`, then resolves once the delivery it starts has settled. */
async function deliveryAfter(change: () => void): Promise<void> {
  const started = Promise.withResolvers<void>();
  const settled = Promise.withResolvers<void>();
  const release = appAtomRegistry.subscribe(dispatchingQueuedMessageIdsAtom, (ids) => {
    if (Object.keys(ids).length > 0) started.resolve();
    else settled.resolve();
  });
  change();
  await started.promise;
  await settled.promise.finally(release);
}

describe("queued delivery timing", () => {
  it("starts a thread's next message only after its interrupted send has finished", async () => {
    setOperateGrant("secondary", true);
    const firstStarted = Promise.withResolvers<void>();
    const finishFirst = Promise.withResolvers<AsyncResult.AsyncResult<object, never>>();
    state.start.mockImplementationOnce(async () => {
      firstStarted.resolve();
      return finishFirst.promise;
    });
    const first = message();
    await state.manager.enqueue(first);
    startDelivery();
    await firstStarted.promise;
    // The queue empties under the running send, then the thread gets its next message.
    await state.manager.remove(first);
    const allDelivered = Promise.withResolvers<void>();
    const release = appAtomRegistry.subscribe(state.manager.queuedMessagesByThreadKeyAtom, () => {
      if (remaining().length === 0) allDelivered.resolve();
    });
    await state.manager.enqueue(
      message({ messageId: MessageId.make("next"), commandId: CommandId.make("next-command") }),
    );
    // The next message waits; only the interrupted send is still marked as sending.
    expect(sendingMessageIds()).toEqual(["message"]);
    expect(state.start).toHaveBeenCalledOnce();
    finishFirst.resolve(AsyncResult.success({}));
    await allDelivered.promise.finally(release);
    expect(state.start).toHaveBeenCalledTimes(2);
  });

  it("sends another thread's message while one thread's send is still running", async () => {
    setOperateGrant("secondary", true);
    const other = { ...state.thread, id: "other" };
    appAtomRegistry.set(state.threadShells, [state.thread, other]);
    const slowStarted = Promise.withResolvers<void>();
    const finishSlow = Promise.withResolvers<AsyncResult.AsyncResult<object, never>>();
    state.start.mockImplementation(async ({ input }: { input: { threadId: string } }) => {
      if (input.threadId !== "thread") return AsyncResult.success({});
      slowStarted.resolve();
      return finishSlow.promise;
    });
    /** Resolves once only these message ids are still queued. */
    const queuedBecomes = (ids: ReadonlyArray<string>) => {
      const reached = Promise.withResolvers<void>();
      const release = appAtomRegistry.subscribe(state.manager.queuedMessagesByThreadKeyAtom, () => {
        if (
          remaining()
            .map((queued) => queued.messageId)
            .join() === ids.join()
        ) {
          reached.resolve();
        }
      });
      return reached.promise.finally(release);
    };
    await state.manager.enqueue(message());
    startDelivery();
    await slowStarted.promise;
    const otherDelivered = queuedBecomes(["message"]);
    await state.manager.enqueue(
      message({
        threadId: ThreadId.make("other"),
        messageId: MessageId.make("other-message"),
        commandId: CommandId.make("other-command"),
      }),
    );
    await otherDelivered;
    const allDelivered = queuedBecomes([]);
    finishSlow.resolve(AsyncResult.success({}));
    await allDelivered;
    expect(state.start).toHaveBeenCalledTimes(2);
  });

  it("waits for durable ownership before dispatching and keeps a known rejection", async () => {
    setOperateGrant("secondary", true);
    const queued = message();
    await state.manager.enqueue(queued);
    const writing = Promise.withResolvers<void>();
    const saved = Promise.withResolvers<void>();
    state.write.mockImplementationOnce(async () => {
      writing.resolve();
      await saved.promise;
    });
    state.start.mockResolvedValueOnce(
      AsyncResult.failure(Cause.fail(new Error("Thread no longer exists"))),
    );
    const drained = runDrain();
    await writing.promise;
    expect(state.start).not.toHaveBeenCalled();
    saved.resolve();
    await drained;
    expect(state.start).toHaveBeenCalledOnce();
    expect(remaining()).toEqual([]);
    expect(state.draftText).toContain(queued.text);
    expect(Object.values(appAtomRegistry.get(threadComposerErrorsAtom))).toEqual([
      { messageId: queued.messageId, message: "Thread no longer exists" },
    ]);
  });

  it("does not start a turn when persisting its uncertain state fails", async () => {
    setOperateGrant("secondary", true);
    const queued = message();
    await state.manager.enqueue(queued);
    state.write.mockRejectedValueOnce(new Error("disk full"));
    await runDrain();
    expect(state.start).not.toHaveBeenCalled();
    expect(remaining()).toEqual([queued]);
  });

  it("retries a persisted existing message with both IDs unchanged", async () => {
    setOperateGrant("secondary", true);
    const queued = message({ deliveryUncertain: true });
    await state.manager.enqueue(queued);
    startDelivery();
    await promptAfter(() =>
      appAtomRegistry.set(state.detail, { status: "live", data: Option.some({ messages: [] }) }),
    );
    expect(state.start).not.toHaveBeenCalled();
    await deliveryAfter(() => state.alert.mock.calls[0]![2]![2]!.onPress!());
    expect(state.start.mock.calls[0]![0].input).toMatchObject({
      commandId: queued.commandId,
      message: { messageId: queued.messageId },
      resendAfterSocketLoss: false,
    });
    expect(remaining()).toEqual([]);
  });

  it("waits for live detail and restores an unmatched message only on edit", async () => {
    const stages: string[] = [];
    state.cleanups.push(
      installSendLogWriter(({ stage }) => {
        stages.push(stage);
      }),
    );
    setOperateGrant("secondary", true);
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    state.cleanups.push(() => vi.useRealTimers());
    const environments = workspaceConnections.environmentsAtom as unknown as Atom.Writable<
      ReadonlyArray<{ environmentId: string; connectionState: string }>
    >;
    const connected = [
      { environmentId: "secondary", environmentLabel: "Office", connectionState: "connected" },
    ];
    state.cleanups.push(() => appAtomRegistry.set(environments, connected));
    await state.manager.enqueue(message());
    state.start.mockResolvedValueOnce(
      AsyncResult.failure(Cause.fail(new Error("Socket is not connected"))),
    );
    await runDrain();
    expect(state.start).toHaveBeenCalledOnce();
    vi.advanceTimersByTime(threadOutboxRetryDelayMs(1));
    expect(state.start).toHaveBeenCalledOnce();

    appAtomRegistry.set(environments, [
      { environmentId: "secondary", connectionState: "disconnected" },
    ]);
    appAtomRegistry.set(state.detail, {
      status: "synchronizing",
      data: Option.some({ messages: [] }),
    });
    appAtomRegistry.set(environments, connected);
    expect(remaining()).toMatchObject([{ deliveryUncertain: true }]);
    await promptAfter(() =>
      appAtomRegistry.set(state.detail, {
        status: "live",
        data: Option.some({ messages: [{ id: "another", text: message().text }] }),
      }),
    );
    expect(state.alert).toHaveBeenCalledOnce();
    expect(remaining()).toHaveLength(1);
    await deliveryAfter(() => state.alert.mock.calls[0]![2]![1]!.onPress?.());
    expect(state.start).toHaveBeenCalledOnce();
    expect(state.draftText).toContain(message().text);
    expect(remaining()).toEqual([]);
    expect(stages).toEqual(["intent", "queued", "edit"]);
  });
});

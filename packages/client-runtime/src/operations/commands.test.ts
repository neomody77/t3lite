import {
  CheckpointId,
  CheckpointRef,
  CheckpointScopeId,
  CommandId,
  EnvironmentId,
  MessageId,
  NodeId,
  ORCHESTRATION_V2_WS_METHODS,
  ProjectId,
  ProviderInstanceId,
  ProviderDriverKind,
  RunId,
  ThreadId,
  TurnItemId,
  WS_METHODS,
  type OrchestrationV2Command,
  type OrchestrationV2ThreadLaunchInput,
  type OrchestrationV2ThreadProjection,
  type ProjectMutation,
} from "@t3tools/contracts";
import { describe, expect, it } from "@effect/vitest";
import * as Cause from "effect/Cause";
import * as SecureRandom from "effect/crypto/SecureRandom";
import * as Deferred from "effect/Deferred";
import * as Effect from "effect/Effect";
import * as Exit from "effect/Exit";
import * as Fiber from "effect/Fiber";
import * as Layer from "effect/Layer";
import * as Option from "effect/Option";
import * as Schema from "effect/Schema";
import * as SubscriptionRef from "effect/SubscriptionRef";
import * as TestClock from "effect/testing/TestClock";
import { RpcClientError } from "effect/rpc";

import {
  AVAILABLE_CONNECTION_STATE,
  PrimaryConnectionTarget,
  type PreparedConnection,
  type SupervisorConnectionState,
} from "../connection/model.ts";
import * as EnvironmentSupervisor from "../connection/supervisor.ts";
import * as RpcSession from "../rpc/session.ts";
import type { WsRpcProtocolClient } from "../rpc/protocol.ts";
import { v2Now, v2Projection, v2ThreadId } from "../state/orchestrationV2TestFixtures.ts";
import {
  archiveThread,
  interruptThreadTurn,
  promoteQueuedRun,
  revertThreadCheckpoint,
  resumeThreadQueue,
  setThreadTag,
  startThreadTurn,
} from "./commands.ts";
import { observePromotions, preparePromotion, promotionOutcome } from "./queuedPromotions.ts";
import { EnvironmentCacheStore } from "../platform/persistence.ts";
import { formatSendLog, installSendLogWriter, type SendLogEntry } from "./sendLog.ts";

function promotionCache(records = new Map<EnvironmentId, string>()) {
  return EnvironmentCacheStore.of({
    queuedPromotions: {
      load: (id) => Effect.sync(() => Option.fromNullishOr(records.get(id))),
      save: (id, value) =>
        Effect.sync(() => {
          if (value === null) records.delete(id);
          else records.set(id, value);
        }),
    },
    loadShell: () => Effect.succeedNone,
    saveShell: () => Effect.void,
    loadThread: () => Effect.succeedNone,
    saveThread: () => Effect.void,
    removeThread: () => Effect.void,
    loadServerConfig: () => Effect.succeedNone,
    saveServerConfig: () => Effect.void,
    loadVcsRefs: () => Effect.succeedNone,
    saveVcsRefs: () => Effect.void,
    removeVcsRefs: () => Effect.void,
    clearVcsRefs: () => Effect.void,
    clear: () => Effect.void,
  });
}

const layerTestRandom = Layer.succeed(
  SecureRandom.SecureRandom,
  SecureRandom.make((size) => new Uint8Array(size)),
);

class Refused extends Schema.TaggedError<Refused>()("Refused", {}) {}

const TARGET = new PrimaryConnectionTarget({
  environmentId: EnvironmentId.make("environment-1"),
  label: "Test environment",
  httpBaseUrl: "https://environment.example.test",
  wsBaseUrl: "wss://environment.example.test",
});

const CONNECTED_STATE: SupervisorConnectionState = {
  ...AVAILABLE_CONNECTION_STATE,
  desired: true,
  phase: "connected",
};

const makeSupervisor = Effect.fn("TestEnvironmentCommands.makeSupervisor")(function* (input: {
  readonly commands: OrchestrationV2Command[];
  readonly projects: ProjectMutation[];
  readonly launches?: OrchestrationV2ThreadLaunchInput[];
  readonly projection?: OrchestrationV2ThreadProjection;
  readonly projectionRequests?: ThreadId[];
  readonly advertiseThreadStop?: boolean;
  readonly loseAck?: boolean;
  readonly beforeAckLoss?: Effect.Effect<void>;
}) {
  const client = {
    [ORCHESTRATION_V2_WS_METHODS.dispatchCommand]: (command: OrchestrationV2Command) =>
      Effect.suspend(() => {
        input.commands.push(command);
        if (input.loseAck)
          return Effect.andThen(
            input.beforeAckLoss ?? Effect.void,
            Effect.failCause(Cause.interrupt()),
          );
        return Effect.succeed({ sequence: input.commands.length });
      }),
    [ORCHESTRATION_V2_WS_METHODS.getThreadProjection]: (requestInput: {
      readonly threadId: ThreadId;
    }) =>
      Effect.sync(() => {
        input.projectionRequests?.push(requestInput.threadId);
        return input.projection ?? v2Projection;
      }),
    [ORCHESTRATION_V2_WS_METHODS.launchThread]: (launchInput: OrchestrationV2ThreadLaunchInput) =>
      Effect.sync(() => {
        input.launches?.push(launchInput);
        return {
          threadId: launchInput.threadId ?? v2ThreadId,
          projection: input.projection ?? v2Projection,
          resumed: false,
        };
      }),
    [WS_METHODS.projectsMutate]: (mutation: ProjectMutation) =>
      Effect.sync(() => {
        input.projects.push(mutation);
        return {
          id: mutation.projectId,
          title: mutation.type === "project.create" ? mutation.title : "Project",
          workspaceRoot:
            mutation.type === "project.create" ? mutation.workspaceRoot : "/workspace/project",
          repositoryIdentity: null,
          faviconPath: null,
          defaultModelSelection: null,
          scripts: [],
          createdAt: "2026-06-06T00:00:00.000Z",
          updatedAt: "2026-06-06T00:00:00.000Z",
          deletedAt: null,
        };
      }),
  } as unknown as WsRpcProtocolClient;
  const session: RpcSession.RpcSession = {
    client,
    initialConfig: Effect.succeed({
      environment: {
        capabilities: {
          repositoryIdentity: true,
          ...(input.advertiseThreadStop === true ? { threadStop: true } : {}),
        },
      },
    } as never),
    subscribeServerConfig: (input = {}) => client.subscribeServerConfig(input),
    ready: Effect.void,
    probe: Effect.void,
    inboundFrames: Effect.succeed(0),
    closed: Effect.never,
  };
  return EnvironmentSupervisor.EnvironmentSupervisor.of({
    target: TARGET,
    state: yield* SubscriptionRef.make(CONNECTED_STATE),
    session: yield* SubscriptionRef.make(Option.some(session)),
    prepared: yield* SubscriptionRef.make(Option.none<PreparedConnection>()),
    connect: Effect.void,
    disconnect: Effect.void,
    retryNow: Effect.void,
  } satisfies EnvironmentSupervisor.EnvironmentSupervisor["Service"]);
});

describe("V2 environment commands", () => {
  it.effect("distinguishes sending a selected queued message from resuming queue order", () =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({ commands, projects: [] });
      const threadId = ThreadId.make("thread-1");
      yield* resumeThreadQueue({
        commandId: CommandId.make("send-selected"),
        threadId,
        runId: RunId.make("selected"),
      }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));
      yield* resumeThreadQueue({
        commandId: CommandId.make("resume-queue"),
        threadId,
      }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

      expect(commands).toEqual([
        { type: "queued-run.start", commandId: "send-selected", threadId, runId: "selected" },
        { type: "queue.resume", queueOnly: true, commandId: "resume-queue", threadId },
      ]);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("preserves caller command ids for idempotent V2 commands", () =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({ commands, projects: [] });

      yield* archiveThread({
        commandId: CommandId.make("queued-command"),
        threadId: ThreadId.make("thread-1"),
      }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

      for (const tagged of [true, false]) {
        yield* setThreadTag({
          commandId: CommandId.make(`label-${tagged}`),
          threadId: ThreadId.make("thread-1"),
          tag: "待验收",
          tagged,
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));
      }

      expect(commands).toEqual([
        { type: "thread.archive", commandId: "queued-command", threadId: "thread-1" },
        {
          type: "thread.tag.set",
          commandId: "label-true",
          threadId: "thread-1",
          tag: "待验收",
          tagged: true,
        },
        {
          type: "thread.tag.set",
          commandId: "label-false",
          threadId: "thread-1",
          tag: "待验收",
          tagged: false,
        },
      ]);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("resolves run ordinal zero to the persisted thread-start checkpoint", () =>
    Effect.gen(function* () {
      const scopeId = CheckpointScopeId.make("checkpoint-scope-root");
      const repositoryScopeId = CheckpointScopeId.make("checkpoint-scope-repository");
      const checkpointId = CheckpointId.make("checkpoint-thread-start");
      const projection: OrchestrationV2ThreadProjection = {
        ...v2Projection,
        checkpoints: [
          {
            id: checkpointId,
            threadId: v2ThreadId,
            scopeId,
            runId: null,
            nodeId: NodeId.make("node-run-1"),
            parentCheckpointId: null,
            ordinalWithinScope: 0,
            appRunOrdinal: null,
            ref: CheckpointRef.make("refs/t3/thread-start"),
            status: "ready",
            files: [],
            capturedAt: v2Now,
          },
          // A tracked repository's first baseline, recorded after the thread's own.
          {
            id: CheckpointId.make("checkpoint-repository-start"),
            threadId: v2ThreadId,
            scopeId: repositoryScopeId,
            runId: null,
            nodeId: NodeId.make("node-run-1"),
            parentCheckpointId: null,
            ordinalWithinScope: 0,
            appRunOrdinal: null,
            ref: CheckpointRef.make("refs/t3/repository-start"),
            status: "ready",
            files: [],
            capturedAt: v2Now,
          },
        ],
        checkpointScopes: [
          {
            id: repositoryScopeId,
            threadId: v2ThreadId,
            runId: null,
            nodeId: NodeId.make("node-run-1"),
            parentScopeId: scopeId,
            providerThreadId: null,
            kind: "manual",
            ordinalWithinParent: 1,
            advancesAppRunCount: false,
            cwd: "/workspace/api",
            label: "api",
            repositoryPath: "/workspace/api",
            createdAt: v2Now,
          },
        ],
      };
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({ commands, projects: [], projection });

      yield* revertThreadCheckpoint({
        commandId: CommandId.make("rollback-thread-start"),
        threadId: v2ThreadId,
        turnCount: 0,
      }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

      expect(commands).toEqual([
        {
          type: "checkpoint.rollback",
          commandId: "rollback-thread-start",
          threadId: v2ThreadId,
          scopeId,
          checkpointId,
        },
      ]);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect.each([null, "/workspace/project-worktrees/feature", "/workspace/project/subdir"])(
    "creates an ordinary thread at %s without Git workspace launch",
    (worktreePath) =>
      Effect.gen(function* () {
        const launches: OrchestrationV2ThreadLaunchInput[] = [];
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({ commands, projects: [], launches });

        yield* startThreadTurn({
          commandId: CommandId.make("launch-existing-worktree"),
          threadId: v2ThreadId,
          message: {
            messageId: MessageId.make("message-existing-worktree"),
            role: "user",
            text: "Continue here",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          titleSeed: "Continue here",
          bootstrap: {
            createThread: {
              projectId: ProjectId.make("project-1"),
              title: "Thread",
              modelSelection: v2Projection.thread.modelSelection,
              runtimeMode: "full-access",
              interactionMode: "default",
              branch: "feature",
              worktreePath,
              createdAt: "2026-06-20T00:00:00.000Z",
            },
          },
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

        expect(launches).toEqual([]);
        expect(commands).toMatchObject([
          {
            type: "thread.create",
            threadId: v2ThreadId,
            branch: null,
            worktreePath,
          },
          { type: "message.dispatch", threadId: v2ThreadId, text: "Continue here" },
        ]);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect(
    "applies unique trimmed initialTags via thread.tag.set between thread creation and dispatch",
    () =>
      Effect.gen(function* () {
        const commands: OrchestrationV2Command[] = [];
        const launches: OrchestrationV2ThreadLaunchInput[] = [];
        const supervisor = yield* makeSupervisor({ commands, projects: [], launches });
        yield* startThreadTurn({
          commandId: CommandId.make("tagged-turn"),
          threadId: v2ThreadId,
          message: {
            messageId: MessageId.make("tagged-message"),
            role: "user",
            text: "Hello from folder",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          bootstrap: {
            createThread: {
              projectId: ProjectId.make("project-1"),
              title: "Thread",
              modelSelection: v2Projection.thread.modelSelection,
              runtimeMode: "full-access",
              interactionMode: "default",
              branch: null,
              worktreePath: null,
              createdAt: "2026-06-20T00:00:00.000Z",
            },
            initialTags: ["SSP", "SSP", "  "],
          },
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

        expect(commands).toMatchObject([
          { type: "thread.create", threadId: v2ThreadId },
          { type: "thread.tag.set", threadId: v2ThreadId, tag: "SSP", tagged: true },
          { type: "message.dispatch", threadId: v2ThreadId, text: "Hello from folder" },
        ]);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect.each([false, true])(
    "rejects required worktree isolation before uploads, creation or dispatch (image=%s)",
    (withImage) =>
      Effect.gen(function* () {
        const commands: OrchestrationV2Command[] = [];
        const launches: OrchestrationV2ThreadLaunchInput[] = [];
        const supervisor = yield* makeSupervisor({ commands, projects: [], launches });
        const error = yield* startThreadTurn({
          commandId: CommandId.make("isolated-turn"),
          threadId: v2ThreadId,
          message: {
            messageId: MessageId.make("isolated-message"),
            role: "user",
            text: "Run in isolation",
            attachments: withImage
              ? [
                  {
                    type: "image",
                    name: "image.png",
                    mimeType: "image/png",
                    sizeBytes: 1,
                    dataUrl: "data:image/png;base64,AA==",
                  },
                ]
              : [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          bootstrap: {
            createThread: {
              projectId: ProjectId.make("project-1"),
              title: "Thread",
              modelSelection: v2Projection.thread.modelSelection,
              runtimeMode: "full-access",
              interactionMode: "default",
              branch: null,
              worktreePath: null,
              createdAt: "2026-06-20T00:00:00.000Z",
            },
            prepareWorktree: { projectCwd: "/project", baseBranch: "main", requireWorktree: true },
          },
        }).pipe(
          Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
          Effect.flip,
        );
        expect(error).toMatchObject({
          _tag: "OrchestrationV2DispatchCommandError",
          commandId: "isolated-turn",
          commandType: "message.dispatch",
        });
        expect(commands).toEqual([]);
        expect(launches).toEqual([]);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect.each(["steer", "restart"] as const)(
    "rejects %s without the original target before dispatch",
    (dispatchMode) =>
      Effect.gen(function* () {
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({ commands, projects: [] });
        const exit = yield* startThreadTurn({
          threadId: v2ThreadId,
          dispatchMode,
          message: {
            messageId: MessageId.make("orphan"),
            role: "user",
            text: "follow-up",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
        }).pipe(
          Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
          Effect.exit,
        );
        expect(Exit.isFailure(exit)).toBe(true);
        expect(commands).toEqual([]);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("binds explicit follow-ups without fetching a newer projection", () =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const projectionRequests: ThreadId[] = [];
      const launches: OrchestrationV2ThreadLaunchInput[] = [];
      const supervisor = yield* makeSupervisor({
        commands,
        projects: [],
        projectionRequests,
        launches,
      });

      for (const [mode, expectedType] of [
        ["queue", "queue_after_active"],
        ["auto", "start_immediately"],
        ["steer", "steer_active"],
        ["restart", "restart_active"],
      ] as const) {
        yield* startThreadTurn({
          commandId: CommandId.make(`command-${mode}`),
          threadId: v2ThreadId,
          message: {
            messageId: MessageId.make(`message-${mode}`),
            role: "user",
            text: mode,
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          dispatchMode: mode,
          targetRunId: RunId.make("observed-run"),
          bootstrap: {
            prepareWorktree: { projectCwd: "/workspace/project/subdir", baseBranch: "legacy" },
          },
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

        expect(commands.at(-1)).toMatchObject({
          type: "message.dispatch",
          dispatchMode: {
            type: expectedType,
            ...(mode === "steer" || mode === "restart" ? { targetRunId: "observed-run" } : {}),
          },
          ...(mode === "auto" ? { deliveryIntent: mode } : {}),
        });
      }
      expect(projectionRequests).toEqual([]);
      expect(commands.every((command) => command.type === "message.dispatch")).toBe(true);
      expect(launches).toEqual([]);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect(
    "sends fallback text only on empty manual continuations for servers without native resume",
    () =>
      Effect.gen(function* () {
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({ commands, projects: [] });
        const resumedRunId = RunId.make("run-interrupted");

        yield* startThreadTurn({
          commandId: CommandId.make("command-resume-empty"),
          threadId: v2ThreadId,
          manualContinuationOfRunId: resumedRunId,
          resumeQueueOnCompletion: true,
          message: {
            messageId: MessageId.make("message-resume-empty"),
            role: "user",
            text: "",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          dispatchMode: "start",
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

        yield* startThreadTurn({
          commandId: CommandId.make("command-resume-text"),
          threadId: v2ThreadId,
          manualContinuationOfRunId: resumedRunId,
          message: {
            messageId: MessageId.make("message-resume-text"),
            role: "user",
            text: "Keep going",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          dispatchMode: "start",
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

        yield* startThreadTurn({
          commandId: CommandId.make("command-start-empty"),
          threadId: v2ThreadId,
          message: {
            messageId: MessageId.make("message-start-empty"),
            role: "user",
            text: "",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          dispatchMode: "start",
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

        expect(commands).toEqual([
          expect.objectContaining({
            type: "message.dispatch",
            commandId: "command-resume-empty",
            threadId: v2ThreadId,
            manualContinuationOfRunId: resumedRunId,
            resumeQueueOnCompletion: true,
            text: "Continue where you left off.",
            dispatchMode: { type: "start_immediately" },
          }),
          expect.objectContaining({
            type: "message.dispatch",
            commandId: "command-resume-text",
            threadId: v2ThreadId,
            manualContinuationOfRunId: resumedRunId,
            text: "Keep going",
            dispatchMode: { type: "start_immediately" },
          }),
          expect.objectContaining({
            type: "message.dispatch",
            commandId: "command-start-empty",
            threadId: v2ThreadId,
            text: "",
            dispatchMode: { type: "start_immediately" },
          }),
        ]);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  // A dead socket reaches the caller as a protocol error, or as an interrupt when
  // the supervisor closes the session before the protocol reports the error.
  it.effect.each([
    [
      "protocol error",
      new RpcClientError.RpcClientError({
        reason: new RpcClientError.RpcClientDefect({
          message: "socket closed",
          cause: new Error("socket closed"),
        }),
      }),
    ],
    ["session close", Effect.failCause(Cause.interrupt())],
  ] as const)("does not replay a message dispatch lost to a %s by default", ([, loss]) =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({ commands, projects: [] });
      const healthySession = Option.getOrThrow(yield* SubscriptionRef.get(supervisor.session));
      const firstAttemptLost = yield* Deferred.make<void>();
      const lostClient = {
        ...healthySession.client,
        [ORCHESTRATION_V2_WS_METHODS.dispatchCommand]: (command: OrchestrationV2Command) =>
          Effect.gen(function* () {
            commands.push(command);
            yield* SubscriptionRef.set(supervisor.session, Option.none());
            yield* Deferred.succeed(firstAttemptLost, undefined);
            return yield* loss;
          }),
      } as unknown as WsRpcProtocolClient;
      yield* SubscriptionRef.set(
        supervisor.session,
        Option.some({ ...healthySession, client: lostClient }),
      );

      const sendFiber = yield* startThreadTurn({
        commandId: CommandId.make("command-lost-ack"),
        threadId: v2ThreadId,
        message: {
          messageId: MessageId.make("message-lost-ack"),
          role: "user",
          text: "hello",
          attachments: [],
        },
        runtimeMode: "full-access",
        interactionMode: "default",
      }).pipe(
        Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
        Effect.forkChild,
      );
      yield* Deferred.await(firstAttemptLost);
      yield* SubscriptionRef.set(supervisor.session, Option.some(healthySession));
      const exit = yield* Fiber.await(sendFiber);

      expect(commands.map((command) => [command.type, command.commandId])).toEqual([
        ["message.dispatch", "command-lost-ack"],
      ]);
      expect(Exit.isFailure(exit)).toBe(true);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("stops resending a message whose dispatch keeps losing the socket", () =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({ commands, projects: [] });
      const healthySession = Option.getOrThrow(yield* SubscriptionRef.get(supervisor.session));
      const dyingClient: WsRpcProtocolClient = {
        ...healthySession.client,
        [ORCHESTRATION_V2_WS_METHODS.dispatchCommand]: (command: OrchestrationV2Command) =>
          Effect.gen(function* () {
            commands.push(command);
            yield* SubscriptionRef.set(
              supervisor.session,
              Option.some({ ...healthySession, client: dyingClient }),
            );
            return yield* new RpcClientError.RpcClientError({
              reason: new RpcClientError.RpcClientDefect({
                message: "socket closed",
                cause: new Error("socket closed"),
              }),
            });
          }),
      } as unknown as WsRpcProtocolClient;
      yield* SubscriptionRef.set(
        supervisor.session,
        Option.some({ ...healthySession, client: dyingClient }),
      );

      const error = yield* startThreadTurn({
        commandId: CommandId.make("command-socket-killer"),
        resendAfterSocketLoss: true,
        threadId: v2ThreadId,
        message: {
          messageId: MessageId.make("message-socket-killer"),
          role: "user",
          text: "hello",
          attachments: [],
        },
        runtimeMode: "full-access",
        interactionMode: "default",
      }).pipe(
        Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
        Effect.flip,
      );

      expect(commands.map((command) => command.commandId)).toEqual([
        "command-socket-killer",
        "command-socket-killer",
        "command-socket-killer",
      ]);
      expect(error._tag).toBe("RpcClientError");
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect(
    "records the message receipt but never logs the payload or blocks a send on storage failure",
    () =>
      Effect.gen(function* () {
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({ commands, projects: [] });
        const entries: SendLogEntry[] = [];
        const uninstall = installSendLogWriter((entry) => {
          entries.push(entry);
          if (entry.stage === "prepare") throw new Error("storage disabled");
          if (entry.stage === "dispatch") return Promise.reject(new Error("storage full"));
        });
        const result = yield* startThreadTurn({
          commandId: CommandId.make("send-once"),
          threadId: v2ThreadId,
          message: {
            messageId: MessageId.make("message-once"),
            role: "user",
            text: "private body",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          dispatchMode: "steer",
          targetRunId: RunId.make("observed-run"),
        }).pipe(
          Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
          Effect.ensuring(Effect.sync(uninstall)),
        );
        expect(result.sequence).toBe(1);
        expect(commands).toHaveLength(1);
        expect(commands[0]).toMatchObject({
          dispatchMode: { type: "steer_active", targetRunId: "observed-run" },
        });
        expect(commands[0]).not.toHaveProperty("deliveryIntent");
        expect(entries.map((entry) => entry.stage)).toEqual(["prepare", "dispatch", "ack"]);
        expect(entries[2]).toMatchObject({
          environmentId: TARGET.environmentId,
          threadId: v2ThreadId,
          commandId: "send-once",
          messageId: "message-once",
          sequence: 1,
          mode: "steer",
        });
        expect(JSON.stringify(entries)).not.toContain("private body");
        expect(formatSendLog(entries)).not.toContain("environment.example.test");
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect.each(["message", "bootstrap"] as const)(
    "times out an unanswered %s without replaying it",
    (stage) =>
      Effect.gen(function* () {
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({ commands, projects: [] });
        const healthySession = Option.getOrThrow(yield* SubscriptionRef.get(supervisor.session));
        const silentClient = {
          ...healthySession.client,
          [ORCHESTRATION_V2_WS_METHODS.dispatchCommand]: (command: OrchestrationV2Command) =>
            Effect.sync(() => commands.push(command)).pipe(Effect.andThen(Effect.never)),
        } as unknown as WsRpcProtocolClient;
        yield* SubscriptionRef.set(
          supervisor.session,
          Option.some({ ...healthySession, client: silentClient }),
        );

        const entries: SendLogEntry[] = [];
        const uninstall = installSendLogWriter((entry) => {
          entries.push(entry);
        });
        const sendFiber = yield* startThreadTurn({
          ...(stage === "bootstrap"
            ? {
                bootstrap: {
                  createThread: {
                    projectId: ProjectId.make("project-1"),
                    title: "Thread",
                    modelSelection: v2Projection.thread.modelSelection,
                    runtimeMode: "full-access" as const,
                    interactionMode: "default" as const,
                    branch: null,
                    worktreePath: null,
                    createdAt: "2026-06-20T00:00:00.000Z",
                  },
                },
              }
            : {}),
          commandId: CommandId.make("command-unanswered"),
          threadId: v2ThreadId,
          message: {
            messageId: MessageId.make("message-unanswered"),
            role: "user",
            text: "hello",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
        }).pipe(
          Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
          Effect.flip,
          Effect.ensuring(Effect.sync(uninstall)),
          Effect.forkChild,
        );
        yield* TestClock.adjust("1 minute");
        expect(entries.map((entry) => entry.stage)).toEqual([
          "prepare",
          stage === "bootstrap" ? "bootstrap" : "dispatch",
          "unconfirmed",
        ]);
        expect(entries.at(-1)?.reason).toBe("timeout");

        expect(sendFiber.pollUnsafe()).toBeDefined();
        expect((yield* Fiber.join(sendFiber))._tag).toBe("EnvironmentRpcUnavailableError");
        expect(commands.map((command) => command.commandId)).toEqual([
          stage === "bootstrap" ? "command-unanswered:create" : "command-unanswered",
        ]);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("holds a lost message through reconnect backoff until disconnect", () =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({ commands, projects: [] });
      const healthySession = Option.getOrThrow(yield* SubscriptionRef.get(supervisor.session));
      const lostClient = {
        ...healthySession.client,
        [ORCHESTRATION_V2_WS_METHODS.dispatchCommand]: (command: OrchestrationV2Command) =>
          Effect.gen(function* () {
            commands.push(command);
            yield* SubscriptionRef.set(supervisor.session, Option.none());
            return yield* new RpcClientError.RpcClientError({
              reason: new RpcClientError.RpcClientDefect({
                message: "socket closed",
                cause: new Error("socket closed"),
              }),
            });
          }),
      } as unknown as WsRpcProtocolClient;
      const send = (resendAfterSocketLoss: boolean) =>
        Effect.gen(function* () {
          yield* SubscriptionRef.set(
            supervisor.session,
            Option.some({ ...healthySession, client: lostClient }),
          );
          return yield* startThreadTurn({
            commandId: CommandId.make(`command-host-gone-${resendAfterSocketLoss}`),
            threadId: v2ThreadId,
            message: {
              messageId: MessageId.make(`message-host-gone-${resendAfterSocketLoss}`),
              role: "user",
              text: "hello",
              attachments: [],
            },
            runtimeMode: "full-access",
            interactionMode: "default",
            resendAfterSocketLoss,
          }).pipe(
            Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
            Effect.flip,
            Effect.forkChild,
          );
        });

      const optedOut = yield* send(false);
      expect((yield* Fiber.join(optedOut))._tag).toBe("RpcClientError");

      const waiting = yield* send(true);
      yield* SubscriptionRef.set(supervisor.state, {
        ...CONNECTED_STATE,
        phase: "backoff" as const,
      });
      yield* TestClock.adjust("2 minutes");
      expect(waiting.pollUnsafe()).toBeUndefined();
      yield* SubscriptionRef.set(supervisor.state, AVAILABLE_CONNECTION_STATE);
      expect((yield* Fiber.join(waiting))._tag).toBe("RpcClientError");
      expect(commands.map((command) => command.commandId)).toEqual([
        "command-host-gone-false",
        "command-host-gone-true",
      ]);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  const promotion = {
    commandId: CommandId.make("original"),
    threadId: v2ThreadId,
    queuedRunId: RunId.make("queued"),
    targetRunId: RunId.make("target"),
    messageId: MessageId.make("queued-user"),
  };
  const queued: OrchestrationV2ThreadProjection["runs"][number] = {
    id: promotion.queuedRunId,
    threadId: v2ThreadId,
    ordinal: 2,
    providerInstanceId: v2Projection.thread.providerInstanceId,
    modelSelection: v2Projection.thread.modelSelection,
    providerThreadId: null,
    userMessageId: promotion.messageId,
    rootNodeId: null,
    activeAttemptId: null,
    status: "queued",
    requestedAt: v2Now,
    startedAt: null,
    completedAt: null,
    checkpointId: null,
    contextHandoffId: null,
  };
  const running = {
    ...queued,
    id: promotion.targetRunId,
    userMessageId: MessageId.make("first"),
    ordinal: 1,
    status: "running" as const,
  };
  const stillQueued = { ...v2Projection, runs: [running, queued] };
  const parked = {
    ...v2Projection,
    runs: [running, { ...queued, steerWhenReadyRunId: running.id }],
  };
  const promotedMessage = {
    id: promotion.messageId,
    threadId: v2ThreadId,
    runId: running.id,
    nodeId: null,
    role: "user" as const,
    createdBy: "user" as const,
    creationSource: "web" as const,
    text: "never persist this",
    attachments: [],
    streaming: false,
    createdAt: v2Now,
    updatedAt: v2Now,
  };
  const delivered = { ...v2Projection, messages: [promotedMessage] };

  it.effect(
    "reuses only the original queued promotion after recreation and refuses a successor",
    () =>
      Effect.gen(function* () {
        const records = new Map<EnvironmentId, string>();
        const commands: OrchestrationV2Command[] = [];
        const send = Effect.fnUntraced(function* (input: typeof promotion, loseAck: boolean) {
          const supervisor = yield* makeSupervisor({
            commands,
            projects: [],
            projection: stillQueued,
            loseAck,
          });
          return yield* promoteQueuedRun(input).pipe(
            Effect.provideService(EnvironmentCacheStore, promotionCache(records)),
            Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
            Effect.exit,
          );
        });
        expect(Exit.isFailure(yield* send(promotion, true))).toBe(true);
        expect(commands).toHaveLength(1);
        expect(records.get(TARGET.environmentId)).toContain("original");
        const retry = { ...promotion, commandId: CommandId.make("unused") };
        expect(
          Exit.isFailure(yield* send({ ...retry, targetRunId: RunId.make("successor") }, false)),
        ).toBe(true);
        expect(commands).toHaveLength(1);
        expect(Exit.isSuccess(yield* send(retry, false))).toBe(true);
        expect(commands).toHaveLength(2);
        expect(commands[1]).toEqual(commands[0]);
        expect(records.size).toBe(0);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("a synchronized successor cannot silently retarget a retry after restart", () =>
    Effect.gen(function* () {
      const records = new Map<EnvironmentId, string>();
      const store = promotionCache(records).queuedPromotions!;
      const successor = { ...running, id: RunId.make("next") };
      const projection = {
        ...v2Projection,
        runs: [{ ...running, status: "completed" as const }, successor, queued],
      };
      yield* preparePromotion(store, TARGET.environmentId, promotion);
      yield* observePromotions(store, TARGET.environmentId, v2ThreadId)(projection);
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({ commands, projects: [], projection });
      const result = yield* promoteQueuedRun({ ...promotion, targetRunId: successor.id }).pipe(
        Effect.provideService(EnvironmentCacheStore, promotionCache(records)),
        Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
        Effect.exit,
      );
      expect(Exit.isFailure(result)).toBe(true);
      expect(commands).toHaveLength(0);
      expect(records.size).toBe(0);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect(
    "settles from synchronized events even when queue cancellation precedes the promoted message",
    () =>
      Effect.gen(function* () {
        const records = new Map<EnvironmentId, string>();
        const cache = promotionCache(records);
        const sync = observePromotions(cache.queuedPromotions, TARGET.environmentId, v2ThreadId);
        const commands: OrchestrationV2Command[] = [];
        const projectionRequests: ThreadId[] = [];
        const supervisor = yield* makeSupervisor({
          commands,
          projects: [],
          projectionRequests,
          loseAck: true,
          beforeAckLoss: Effect.gen(function* () {
            expect(records.get(TARGET.environmentId)).toContain("original");
            yield* sync({ ...v2Projection, runs: [{ ...queued, status: "cancelled" }] });
            expect(records.size).toBe(1);
            yield* sync(delivered);
          }),
        });
        yield* promoteQueuedRun(promotion).pipe(
          Effect.provideService(EnvironmentCacheStore, cache),
          Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
        );
        expect(projectionRequests).toEqual([]);
        expect(commands).toHaveLength(1);
        expect(records.size).toBe(0);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("expires unresolved promotion metadata without a write to the server", () =>
    Effect.gen(function* () {
      const records = new Map<EnvironmentId, string>();
      const store = promotionCache(records).queuedPromotions!;
      yield* preparePromotion(store, TARGET.environmentId, promotion);
      yield* TestClock.adjust("8 days");
      yield* observePromotions(store, TARGET.environmentId, v2ThreadId)(stillQueued);
      expect(records.size).toBe(0);
    }),
  );

  it.effect.each([parked, delivered])(
    "recovers a lost promotion reply from a read without replay",
    (projection) =>
      Effect.gen(function* () {
        const records = new Map<EnvironmentId, string>();
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({
          commands,
          projects: [],
          projection,
          loseAck: true,
        });
        yield* promoteQueuedRun(promotion).pipe(
          Effect.provideService(EnvironmentCacheStore, promotionCache(records)),
          Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
        );
        expect(commands).toHaveLength(1);
        expect(records.size).toBe(0);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("reconciles live thread evidence across restarts and isolates environments", () =>
    Effect.gen(function* () {
      const records = new Map<EnvironmentId, string>();
      const env = TARGET.environmentId;
      const other = EnvironmentId.make("another");
      const store = promotionCache(records).queuedPromotions!;
      const { entry } = yield* preparePromotion(store, env, promotion);
      yield* preparePromotion(store, other, promotion);
      const sync = observePromotions(promotionCache(records).queuedPromotions, env, v2ThreadId);
      yield* sync(v2Projection);
      yield* sync({
        ...v2Projection,
        messages: [
          { ...promotedMessage, runId: RunId.make("successor") },
          { ...promotedMessage, id: MessageId.make("unrelated") },
        ],
      });
      expect(records.size).toBe(2);
      expect(records.get(env)).not.toContain(promotedMessage.text);
      expect(
        promotionOutcome(entry, { ...v2Projection, runs: [{ ...queued, status: "cancelled" }] }),
      ).toBe("obsolete");
      yield* sync(delivered);
      expect([...records.keys()]).toEqual([other]);
      yield* observePromotions(store, other, v2ThreadId)(null);
      expect(records.size).toBe(0);
    }),
  );

  const turnSends = [
    {
      name: "new thread's first message",
      method: ORCHESTRATION_V2_WS_METHODS.dispatchCommand,
      send: (commandId: CommandId) =>
        startThreadTurn({
          commandId,
          threadId: v2ThreadId,
          message: {
            messageId: MessageId.make(commandId),
            role: "user",
            text: "hi",
            attachments: [],
          },
          runtimeMode: "full-access",
          interactionMode: "default",
          bootstrap: {
            createThread: {
              projectId: ProjectId.make("project-1"),
              title: "Thread",
              modelSelection: v2Projection.thread.modelSelection,
              runtimeMode: "full-access",
              interactionMode: "default",
              branch: null,
              worktreePath: null,
              createdAt: "2026-06-20T00:00:00.000Z",
            },
          },
        }),
    },
    {
      name: "queued message sent now",
      method: ORCHESTRATION_V2_WS_METHODS.dispatchCommand,
      send: (commandId: CommandId) =>
        resumeThreadQueue({ commandId, threadId: v2ThreadId, runId: RunId.make("queued") }),
    },
    {
      name: "queued message steered",
      method: ORCHESTRATION_V2_WS_METHODS.dispatchCommand,
      send: (commandId: CommandId) =>
        promoteQueuedRun({
          commandId,
          threadId: v2ThreadId,
          messageId: MessageId.make("queued-message"),
          queuedRunId: RunId.make("queued"),
          targetRunId: RunId.make("running"),
        }),
    },
  ] as const;

  const sendFailingFirstAttempt = Effect.fn("TestEnvironmentCommands.sendFailingFirstAttempt")(
    function* (turnSend: (typeof turnSends)[number], failure: Effect.Effect<never, Refused>) {
      const supervisor = yield* makeSupervisor({ commands: [], projects: [], launches: [] });
      const healthySession = Option.getOrThrow(yield* SubscriptionRef.get(supervisor.session));
      const attempts: string[] = [];
      const firstAttemptFailed = yield* Deferred.make<void>();
      const healthyMethod = (
        healthySession.client as unknown as Record<
          string,
          (input: unknown) => Effect.Effect<unknown>
        >
      )[turnSend.method]!;
      const failingClient = {
        ...healthySession.client,
        [turnSend.method]: (input: { readonly commandId: CommandId }) =>
          Effect.gen(function* () {
            if (input.commandId.endsWith(":create")) return yield* healthyMethod(input);
            attempts.push(input.commandId);
            if (attempts.length > 1) return yield* healthyMethod(input);
            yield* SubscriptionRef.set(supervisor.session, Option.none());
            yield* Deferred.succeed(firstAttemptFailed, undefined);
            return yield* failure;
          }),
      } as unknown as WsRpcProtocolClient;
      yield* SubscriptionRef.set(
        supervisor.session,
        Option.some({ ...healthySession, client: failingClient }),
      );
      type Send = ReturnType<(typeof turnSends)[number]["send"]>;
      const send: Effect.Effect<
        Effect.Success<Send>,
        Effect.Error<Send>,
        Effect.Services<Send>
      > = turnSend.send(CommandId.make("command-turn-send"));
      const sendFiber = yield* send.pipe(
        Effect.provideService(EnvironmentCacheStore, promotionCache()),
        Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
        Effect.forkChild,
      );
      yield* Deferred.await(firstAttemptFailed);
      yield* SubscriptionRef.set(
        supervisor.session,
        Option.some({ ...healthySession, client: failingClient }),
      );
      return { exit: yield* Fiber.await(sendFiber), attempts };
    },
  );

  it.effect.each(turnSends)("does not replay a $name lost to a session close", (turnSend) =>
    Effect.gen(function* () {
      const { exit, attempts } = yield* sendFailingFirstAttempt(
        turnSend,
        Effect.failCause(Cause.interrupt()),
      );

      expect(attempts).toEqual(["command-turn-send"]);
      expect(Exit.isFailure(exit)).toBe(true);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("doesn't resend a new thread's first message the server refused", () =>
    Effect.gen(function* () {
      const { exit, attempts } = yield* sendFailingFirstAttempt(
        turnSends[0],
        Effect.fail(new Refused()),
      );

      expect(attempts).toEqual(["command-turn-send"]);
      expect(Exit.isFailure(exit)).toBe(true);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("Stop with no run left ends the thread's pull request watches", () =>
    Effect.gen(function* () {
      const link = {
        host: "github.com",
        repository: "pingdotgg/t3code",
        url: "https://github.com/pingdotgg/t3code/pull/7",
        source: "agent" as const,
        linkedAt: "2026-10-05T00:00:00.000Z",
        snapshot: null,
        stack: null,
      };
      const watch = {
        startedAt: "2026-10-05T00:00:00.000Z",
        headSha: null,
        failedChecks: [],
        passed: false,
        passedChecks: [],
        remarksThrough: "2026-10-05T00:00:00.000Z",
        remarkIds: [],
        conflicting: false,
        wakes: 0,
      };
      const projection: OrchestrationV2ThreadProjection = {
        ...v2Projection,
        thread: {
          ...v2Projection.thread,
          pullRequests: [
            { ...link, number: 7, watch },
            { ...link, number: 8 },
            { ...link, number: 9, source: "stack-dismissed", watch },
          ],
        },
      };
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({ commands, projects: [], projection });

      yield* interruptThreadTurn({ threadId: v2ThreadId }).pipe(
        Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
      );

      expect(commands).toEqual([
        {
          type: "thread.pull-request.watch",
          commandId: expect.any(String),
          threadId: v2ThreadId,
          host: "github.com",
          repository: "pingdotgg/t3code",
          number: 7,
          watching: false,
        },
      ]);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect.each(["waiting", "completed", "rolled_back"] as const)(
    "dispatches Stop for %s runs with background commands except rollback",
    (status) =>
      Effect.gen(function* () {
        const waitingRunId = RunId.make("run-waiting");
        const projection: OrchestrationV2ThreadProjection = {
          ...v2Projection,
          runs: [
            {
              id: waitingRunId,
              threadId: v2ThreadId,
              ordinal: 1,
              providerInstanceId: v2Projection.thread.providerInstanceId,
              modelSelection: v2Projection.thread.modelSelection,
              providerThreadId: null,
              userMessageId: MessageId.make("message-waiting"),
              rootNodeId: null,
              activeAttemptId: null,
              status,
              requestedAt: v2Now,
              startedAt: v2Now,
              completedAt: null,
              checkpointId: null,
              contextHandoffId: null,
            },
          ],
          turnItems: [
            {
              id: TurnItemId.make("background-command"),
              threadId: v2ThreadId,
              runId: waitingRunId,
              nodeId: null,
              providerThreadId: null,
              providerTurnId: null,
              nativeItemRef: null,
              parentItemId: null,
              ordinal: 1,
              status: "running",
              title: null,
              startedAt: v2Now,
              completedAt: null,
              updatedAt: v2Now,
              type: "command_execution",
              input: "vp run dev",
            },
          ],
        };
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({ commands, projects: [], projection });

        const result = yield* interruptThreadTurn({ threadId: v2ThreadId }).pipe(
          Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
        );

        expect(result).toEqual({ sequence: status === "rolled_back" ? 0 : 1 });
        expect(commands).toEqual(
          status === "rolled_back"
            ? []
            : [
                {
                  type: "run.interrupt",
                  commandId: expect.any(String),
                  threadId: v2ThreadId,
                  runId: waitingRunId,
                  holdQueue: true,
                },
              ],
        );
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("a missing child never reports a successful stop or interrupts its parent", () =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({
        commands,
        projects: [],
        projection: { ...v2Projection, subagents: [] },
      });
      const error = yield* interruptThreadTurn({
        commandId: CommandId.make("stop-missing"),
        threadId: v2ThreadId,
        subagentId: NodeId.make("missing"),
      }).pipe(
        Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
        Effect.flip,
      );
      expect(error).toMatchObject({ commandType: "subagent.stop", commandId: "stop-missing" });
      expect(commands).toEqual([]);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect(
    "a native subagent stop targets its owning run rather than holding the parent queue",
    () =>
      Effect.gen(function* () {
        const subagentId = NodeId.make("native-subagent");
        const runId = RunId.make("settled-owner-run");
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({
          commands,
          projects: [],
          projection: {
            ...v2Projection,
            subagents: [
              {
                id: subagentId,
                threadId: v2ThreadId,
                runId,
                parentNodeId: NodeId.make("owner-node"),
                origin: "provider_native",
                createdBy: "agent",
                driver: ProviderDriverKind.make("claudeAgent"),
                providerInstanceId: ProviderInstanceId.make("claudeAgent"),
                providerThreadId: null,
                childThreadId: ThreadId.make("native-child-thread"),
                nativeTaskRef: null,
                prompt: "Work",
                title: null,
                model: null,
                result: null,
                status: "running",
                startedAt: v2Now,
                completedAt: null,
                updatedAt: v2Now,
              },
            ],
          },
        });
        yield* interruptThreadTurn({
          commandId: CommandId.make("native-stop"),
          threadId: v2ThreadId,
          subagentId,
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));
        expect(commands).toEqual([
          {
            type: "subagent.stop",
            commandId: "native-stop",
            threadId: v2ThreadId,
            runId,
            subagentId,
          },
        ]);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect(
    "an app-owned subagent stop asks the parent to clear an orphan, then stops the child",
    () =>
      Effect.gen(function* () {
        const subagentId = NodeId.make("app-owned-subagent");
        const runId = RunId.make("parent-run");
        const childThreadId = ThreadId.make("app-owned-child-thread");
        const commands: OrchestrationV2Command[] = [];
        const supervisor = yield* makeSupervisor({
          commands,
          projects: [],
          advertiseThreadStop: true,
          projection: {
            ...v2Projection,
            subagents: [
              {
                id: subagentId,
                threadId: v2ThreadId,
                runId,
                parentNodeId: NodeId.make("owner-node"),
                origin: "app_owned",
                createdBy: "agent",
                driver: ProviderDriverKind.make("codex"),
                providerInstanceId: ProviderInstanceId.make("codex"),
                providerThreadId: null,
                childThreadId,
                nativeTaskRef: null,
                prompt: "Work",
                title: null,
                model: null,
                result: null,
                status: "running",
                startedAt: v2Now,
                completedAt: null,
                updatedAt: v2Now,
              },
            ],
          },
        });
        yield* interruptThreadTurn({
          commandId: CommandId.make("lineage-stop"),
          threadId: v2ThreadId,
          subagentId,
          // A parent run must not be interrupted on the child thread.
          runId,
        }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));
        expect(commands).toEqual([
          {
            type: "subagent.stop",
            commandId: expect.any(String),
            threadId: v2ThreadId,
            runId,
            subagentId,
          },
          { type: "thread.stop", commandId: "lineage-stop", threadId: childThreadId },
        ]);
      }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("keeps ordinary Stop targeted even when thread.stop is available", () =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const supervisor = yield* makeSupervisor({
        commands,
        projects: [],
        advertiseThreadStop: true,
      });
      const input = {
        commandId: CommandId.make("stop-run"),
        threadId: v2ThreadId,
        runId: RunId.make("observed"),
      };
      yield* interruptThreadTurn(input).pipe(
        Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor),
      );
      expect(commands).toEqual([{ ...input, type: "run.interrupt", holdQueue: true }]);
    }).pipe(Effect.provide(layerTestRandom)),
  );

  it.effect("stops a thread without relying on background work in the history window", () =>
    Effect.gen(function* () {
      const commands: OrchestrationV2Command[] = [];
      const projectionRequests: ThreadId[] = [];
      const supervisor = yield* makeSupervisor({
        commands,
        projects: [],
        projectionRequests,
        advertiseThreadStop: true,
      });

      const result = yield* interruptThreadTurn({
        commandId: CommandId.make("stop-outside-history-window"),
        threadId: v2ThreadId,
      }).pipe(Effect.provideService(EnvironmentSupervisor.EnvironmentSupervisor, supervisor));

      expect(result).toEqual({ sequence: 1 });
      expect(projectionRequests).toEqual([]);
      expect(commands).toEqual([
        {
          type: "thread.stop",
          commandId: "stop-outside-history-window",
          threadId: v2ThreadId,
        },
      ]);
    }).pipe(Effect.provide(layerTestRandom)),
  );
});

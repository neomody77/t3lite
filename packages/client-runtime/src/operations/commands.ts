import { msg } from "gt-i18n";
import { translatableMessage } from "../errors/translatable.ts";
import { remapComposerContextAttachments } from "@t3tools/shared/composerContextReferences";
import {
  type ThreadLinkedPullRequest,
  CommandId,
  CheckpointId,
  CheckpointScopeId,
  ORCHESTRATION_V2_WS_METHODS,
  OrchestrationV2CheckpointUnavailableError,
  OrchestrationV2DispatchCommandError,
  WS_METHODS,
  type ChatAttachment,
  MessageId,
  type ModelSelection,
  type NodeId,
  type OrchestrationV2Command,
  type OrchestrationV2CreationSource,
  type PlanId,
  type ProjectId,
  type ProjectIconOverride,
  type ProjectScript,
  type ProjectTrackedFolder,
  type ProviderApprovalDecision,
  type ProviderInteractionMode,
  type ProviderUserInputAnswers,
  type RunId,
  type RuntimeMode,
  type RuntimeRequestId,
  type ThreadId,
  type ThreadEnvMode,
  type UploadChatAttachment,
  type GuestMessageId,
} from "@t3tools/contracts";
import { derivePendingBackgroundWork } from "@t3tools/shared/orchestrationV2PendingBackgroundWork";
import { visibleThreadPullRequests } from "@t3tools/shared/threadPullRequests";
import * as SecureRandom from "effect/crypto/SecureRandom";
import * as Cause from "effect/Cause";
import * as Effect from "effect/Effect";
import * as Exit from "effect/Exit";
import * as Option from "effect/Option";
import * as Stream from "effect/Stream";
import * as SubscriptionRef from "effect/SubscriptionRef";

import * as EnvironmentSupervisor from "../connection/supervisor.ts";
import { EnvironmentCacheStore } from "../platform/persistence.ts";
import {
  forgetPromotion,
  preparePromotion,
  promotionOutcome,
  watchPromotion,
} from "./queuedPromotions.ts";
import {
  EnvironmentRpcUnavailableError,
  getInitialServerConfig,
  isRpcClientError,
  request,
  requestGuarded,
} from "../rpc/client.ts";
import { repositoryCheckpointScopeIds } from "../state/threadRepositories.ts";

import { recordSendEvent, type SendLogEntry } from "./sendLog.ts";

interface CommandMetadata {
  readonly commandId?: CommandId;
  readonly createdAt?: string;
  readonly creationSource?: OrchestrationV2CreationSource;
}

export interface CreateProjectInput extends CommandMetadata {
  readonly projectId: ProjectId;
  readonly title: string;
  readonly workspaceRoot: string;
  readonly createWorkspaceRootIfMissing?: boolean;
  readonly defaultModelSelection?: ModelSelection | null;
  readonly scripts?: ReadonlyArray<ProjectScript>;
  readonly trackedFolders?: ReadonlyArray<ProjectTrackedFolder>;
}

export interface UpdateProjectInput extends CommandMetadata {
  readonly projectId: ProjectId;
  readonly title?: string;
  readonly workspaceRoot?: string;
  readonly defaultModelSelection?: ModelSelection | null;
  readonly autoPull?: boolean;
  readonly projectIcon?: ProjectIconOverride | null;
  readonly faviconPath?: string | null;
  readonly defaultThreadEnvMode?: ThreadEnvMode | null;
  readonly scripts?: ReadonlyArray<ProjectScript>;
  /** Replaces the whole list. Paths only mean something on the project's own environment. */
  readonly trackedFolders?: ReadonlyArray<ProjectTrackedFolder>;
  /** Added to, and removed by path from, the list as the server has it. */
  readonly trackFolders?: ReadonlyArray<ProjectTrackedFolder>;
  readonly untrackFolders?: ReadonlyArray<string>;
  readonly pinned?: boolean;
  readonly archived?: boolean;
}

export interface DeleteProjectInput extends CommandMetadata {
  readonly projectId: ProjectId;
  readonly force?: boolean;
}

export interface CreateThreadInput extends CommandMetadata {
  readonly threadId: ThreadId;
  readonly projectId: ProjectId;
  readonly title: string;
  readonly modelSelection: ModelSelection;
  readonly runtimeMode: RuntimeMode;
  readonly interactionMode: ProviderInteractionMode;
  readonly branch: string | null;
  readonly worktreePath: string | null;
}

export interface ThreadCommandInput extends CommandMetadata {
  readonly threadId: ThreadId;
}

export interface DeleteThreadInput extends ThreadCommandInput {
  /** The server deletes only a thread with no runs and no messages. */
  readonly onlyIfUnused?: boolean;
}
export type ArchiveThreadInput = ThreadCommandInput;
export type UnarchiveThreadInput = ThreadCommandInput;
export type SettleThreadInput = ThreadCommandInput;

export interface UnsettleThreadInput extends ThreadCommandInput {
  readonly reason: "user";
  readonly restoreUnsettledAt?: string | null;
}

export interface PinThreadInput extends ThreadCommandInput {
  readonly orderKey?: string;
}
export type UnpinThreadInput = ThreadCommandInput;

export interface ReorderPinnedThreadInput extends ThreadCommandInput {
  readonly orderKey: string;
}

export interface ReorderActiveThreadInput extends ThreadCommandInput {
  readonly orderKey: string;
}

export interface SnoozeThreadInput extends ThreadCommandInput {
  readonly snoozedUntil: string;
}

export interface UnsnoozeThreadInput extends ThreadCommandInput {
  readonly reason: "user";
}

export interface VisitThreadInput extends ThreadCommandInput {
  readonly visitedAt: string;
  /** Counts toward search frecency; `searchQuery` is the palette query that picked it. */
  readonly opened?: boolean;
  readonly searchQuery?: string;
}

export type MarkThreadUnreadInput = ThreadCommandInput;

export interface UpdateThreadMetadataInput extends ThreadCommandInput {
  readonly limitRecovery?: import("@t3tools/contracts").OrchestrationV2LimitRecoveryUpdate | null;
  readonly title?: string;
  readonly modelSelection?: ModelSelection;
  readonly branch?: string | null;
  readonly worktreePath?: string | null;
  readonly regenerateTitle?: boolean;
  readonly linkedPullRequest?: ThreadLinkedPullRequest | null;
  readonly expectedEmpty?: boolean;
}

export interface SetThreadRuntimeModeInput extends ThreadCommandInput {
  readonly runtimeMode: RuntimeMode;
}

export interface SetThreadInteractionModeInput extends ThreadCommandInput {
  readonly interactionMode: ProviderInteractionMode;
}

interface StartThreadBootstrap {
  readonly createThread?: {
    readonly projectId: ProjectId;
    readonly title: string;
    readonly modelSelection: ModelSelection;
    readonly runtimeMode: RuntimeMode;
    readonly interactionMode: ProviderInteractionMode;
    readonly branch: string | null;
    readonly worktreePath: string | null;
    readonly createdAt: string;
  };
  readonly initialTags?: ReadonlyArray<string>;
  readonly initialSkillOverrides?: Readonly<Record<string, boolean>>;
  readonly prepareWorktree?: {
    readonly requireWorktree?: boolean;
    readonly projectCwd: string;
    readonly baseBranch: string;
    readonly branch?: string;
    readonly startFromOrigin?: boolean;
    /** Tracked repositories to give a worktree; absent leaves the choice to the server. */
    readonly repositories?: ReadonlyArray<{ readonly path: string }>;
  };
  readonly runSetupScript?: boolean;
}

export interface StartThreadTurnInput extends ThreadCommandInput {
  readonly manualContinuationOfRunId?: RunId;
  readonly resumeQueueOnCompletion?: boolean;
  readonly message: {
    readonly messageId: MessageId;
    readonly role: "user";
    readonly text: string;
    readonly attachments: ReadonlyArray<ChatAttachment | UploadChatAttachment>;
    readonly context?: import("@t3tools/contracts").OrchestrationMessageContext;
    readonly idleCompaction?: import("@t3tools/contracts").OrchestrationV2IdleCompaction;
  };
  readonly modelSelection?: ModelSelection;
  readonly titleSeed?: string;
  readonly runtimeMode: RuntimeMode;
  readonly interactionMode: ProviderInteractionMode;
  readonly bootstrap?: StartThreadBootstrap;
  readonly sourceProposedPlan?: { readonly threadId: ThreadId; readonly planId: PlanId };
  readonly targetRunId?: RunId;
  readonly dispatchMode?: "auto" | "queue" | "steer" | "restart" | "start";
  /** Start a new provider session; needs the server's `freshContext` capability. */
  readonly freshContext?: boolean;
  /** Defaults to false: a lost reply does not imply the server rejected the write. */
  readonly resendAfterSocketLoss?: boolean;
}

export interface InterruptThreadTurnInput extends ThreadCommandInput {
  readonly runId?: RunId;
  readonly subagentId?: NodeId;
  readonly turnId?: string;
}

export interface RespondToThreadApprovalInput extends ThreadCommandInput {
  readonly requestId: RuntimeRequestId;
  readonly decision: ProviderApprovalDecision;
  readonly feedback?: string;
}

export interface RespondToThreadUserInputInput extends ThreadCommandInput {
  readonly requestId: RuntimeRequestId;
  readonly answers: ProviderUserInputAnswers;
  readonly attachmentsByQuestionId?: import("@t3tools/contracts").UserInputAttachments;
}

export interface DismissThreadUserInputInput extends ThreadCommandInput {
  readonly requestId: RuntimeRequestId;
}

export interface RevertThreadCheckpointInput extends ThreadCommandInput {
  readonly restoreFiles?: boolean;
  readonly checkpointId?: string;
  readonly scopeId?: string;
  readonly turnCount?: number;
}

export type StopThreadSessionInput = ThreadCommandInput;

export interface ForkThreadFromRunInput extends CommandMetadata {
  readonly sourceThreadId: ThreadId;
  readonly targetThreadId: ThreadId;
  readonly runId: RunId;
  readonly title?: string;
}

export interface ForkSideChatInput extends CommandMetadata {
  readonly sourceThreadId: ThreadId;
  readonly targetThreadId: ThreadId;
  readonly title?: string;
}

export interface MergeThreadBackInput extends CommandMetadata {
  readonly sourceThreadId: ThreadId;
  readonly targetThreadId: ThreadId;
  readonly runId: RunId;
}

export interface ResumeThreadQueueInput extends ThreadCommandInput {
  readonly runId?: RunId;
}

export interface PromoteQueuedRunInput extends ThreadCommandInput {
  readonly messageId: MessageId;
  readonly queuedRunId: RunId;
  readonly targetRunId: RunId;
}

export interface CancelQueuedRunInput extends ThreadCommandInput {
  readonly runId: RunId;
}

export interface RetryWorkspacePreparationInput extends ThreadCommandInput {
  readonly runId: RunId;
}

export interface EditQueuedRunInput extends ThreadCommandInput {
  readonly modelSelection?: ModelSelection;
  readonly runId: RunId;
  readonly text: string;
  /**
   * Full replacement attachment list for the queued message. Omitted =
   * text-only edit that leaves attachments untouched.
   */
  readonly edit?: {
    readonly messageId: MessageId;
    readonly attachments: ReadonlyArray<ChatAttachment | UploadChatAttachment>;
    readonly context?: import("@t3tools/contracts").OrchestrationMessageContext;
  };
}

const allocateCommandId = Effect.fn("EnvironmentCommands.allocateCommandId")(function* (
  input: CommandMetadata,
) {
  if (input.commandId !== undefined) return input.commandId;
  const random = yield* SecureRandom.SecureRandom;
  return CommandId.make(yield* random.uuidV4());
});

const dispatch = (command: OrchestrationV2Command) =>
  request(ORCHESTRATION_V2_WS_METHODS.dispatchCommand, command);

// The socket can close after the server accepted the frame but before it answered.
// The server replays an accepted commandId from its receipt, so the same command
// waits out reconnect backoff until the supervisor stops trying. The resend cap
// stops a frame that kills the socket from looping.
const MAX_LOST_TRANSPORT_RESENDS = 2;

// A live socket can still carry a command the host never answers; the heartbeat
// alone would leave the send pending forever.
const MESSAGE_DISPATCH_TIMEOUT = "60 seconds";

const resendAfterSocketLoss = Effect.fn("EnvironmentCommands.resendAfterSocketLoss")(function* <
  A,
  E,
  R,
>(attempt: Effect.Effect<A, E, R>) {
  const supervisor = yield* EnvironmentSupervisor.EnvironmentSupervisor;
  for (let resends = 0; ; resends += 1) {
    const attemptSession = yield* SubscriptionRef.get(supervisor.session);
    const exit = yield* Effect.exit(attempt);
    if (Exit.isSuccess(exit)) return exit.value;
    // Closing the session interrupts the request, which can beat the protocol error.
    const lostTransport =
      Cause.hasInterruptsOnly(exit.cause) ||
      exit.cause.reasons.some((reason) => reason._tag === "Fail" && isRpcClientError(reason.error));
    if (!lostTransport || resends >= MAX_LOST_TRANSPORT_RESENDS) return yield* exit;
    const replacement = yield* Effect.raceFirst(
      SubscriptionRef.changes(supervisor.session).pipe(
        Stream.filter(
          (session) =>
            Option.isSome(session) &&
            !(Option.isSome(attemptSession) && session.value === attemptSession.value),
        ),
        Stream.runHead,
      ),
      SubscriptionRef.changes(supervisor.state).pipe(
        Stream.filter((state) => state.phase === "available" || state.phase === "blocked"),
        Stream.runHead,
        Effect.as(Option.none()),
      ),
    );
    if (Option.isNone(replacement)) return yield* exit;
  }
});

type SendIdentity = Pick<
  SendLogEntry,
  "environmentId" | "threadId" | "messageId" | "commandId" | "mode" | "attachmentCount"
>;

function failureReason(cause: Cause.Cause<unknown>): NonNullable<SendLogEntry["reason"]> {
  if (Cause.hasInterruptsOnly(cause)) return "interrupted";
  for (const reason of cause.reasons) {
    if (reason._tag !== "Fail") continue;
    const error = reason.error;
    if (isRpcClientError(error)) return "transport";
    if (typeof error === "object" && error !== null && "_tag" in error) {
      if (error._tag === "EnvironmentRpcUnavailableError") return "transport";
      if (error._tag === "EnvironmentAuthorizationError") return "denied";
      if (error._tag === "OrchestrationV2DispatchCommandError") return "refused";
    }
  }
  return "unknown";
}

const sendWithTimeout = Effect.fn("EnvironmentCommands.sendWithTimeout")(function* <
  A extends { readonly sequence: number },
  E,
  R,
>(
  send: Effect.Effect<A, E, R>,
  resend: boolean,
  identity: SendIdentity,
  stage: "bootstrap" | "dispatch",
) {
  const supervisor = yield* EnvironmentSupervisor.EnvironmentSupervisor;
  const attempt = Effect.suspend(() => {
    recordSendEvent({ ...identity, stage });
    let timedOut = false;
    return send.pipe(
      Effect.timeoutOrElse({
        duration: MESSAGE_DISPATCH_TIMEOUT,
        orElse: () => {
          timedOut = true;
          return Effect.fail(
            new EnvironmentRpcUnavailableError({
              environmentId: supervisor.target.environmentId,
              ...translatableMessage(
                msg("{host} did not confirm the message within 60 seconds.", {
                  host: supervisor.target.label,
                }),
              ),
            }),
          );
        },
      }),
      Effect.onExit((exit) =>
        Effect.sync(() => {
          if (Exit.isSuccess(exit)) {
            // Creating a thread alone does not acknowledge its first message.
            if (stage === "dispatch")
              recordSendEvent({ ...identity, stage: "ack", sequence: exit.value.sequence });
            return;
          }
          const reason = timedOut ? "timeout" : failureReason(exit.cause);
          recordSendEvent({
            ...identity,
            stage: reason === "denied" || reason === "refused" ? "rejected" : "unconfirmed",
            reason,
          });
        }),
      ),
    );
  });
  return yield* resend ? resendAfterSocketLoss(attempt) : attempt;
});

const getProjection = (threadId: ThreadId) =>
  request(ORCHESTRATION_V2_WS_METHODS.getThreadProjection, { threadId });

const persistAttachments = Effect.fn("EnvironmentCommands.persistAttachments")(function* (
  threadId: ThreadId,
  messageId: MessageId,
  attachments: ReadonlyArray<ChatAttachment | UploadChatAttachment>,
) {
  const stored = attachments.filter(
    (attachment): attachment is ChatAttachment => !("dataUrl" in attachment),
  );
  const uploads = attachments.filter(
    (attachment): attachment is UploadChatAttachment => "dataUrl" in attachment,
  );
  if (uploads.length === 0) return stored;
  const result = yield* request(WS_METHODS.assetsPersistChatAttachments, {
    threadId,
    messageId,
    attachments: uploads,
  });
  if (stored.length === 0) return result.attachments;
  const byUpload = new Map(
    uploads.map((attachment, index) => [attachment, result.attachments[index]]),
  );
  return attachments.flatMap((attachment) => {
    if (!("dataUrl" in attachment)) return [attachment];
    const persisted = byUpload.get(attachment);
    return persisted === undefined ? [] : [persisted];
  });
});

const mutateProject = Effect.fn("EnvironmentCommands.mutateProject")(function* (
  mutation:
    | {
        readonly type: "project.create";
        readonly commandId: CommandId;
        readonly projectId: ProjectId;
        readonly title: string;
        readonly workspaceRoot: string;
        readonly createWorkspaceRootIfMissing?: boolean;
        readonly defaultModelSelection?: ModelSelection | null;
        readonly scripts?: ReadonlyArray<ProjectScript>;
        readonly trackedFolders?: ReadonlyArray<ProjectTrackedFolder>;
      }
    | {
        readonly type: "project.update";
        readonly commandId: CommandId;
        readonly projectId: ProjectId;
        readonly title?: string;
        readonly workspaceRoot?: string;
        readonly defaultModelSelection?: ModelSelection | null;
        readonly scripts?: ReadonlyArray<ProjectScript>;
        readonly trackedFolders?: ReadonlyArray<ProjectTrackedFolder>;
        readonly trackFolders?: ReadonlyArray<ProjectTrackedFolder>;
        readonly untrackFolders?: ReadonlyArray<string>;
      }
    | {
        readonly type: "project.delete";
        readonly commandId: CommandId;
        readonly projectId: ProjectId;
        readonly force?: boolean;
      },
) {
  return yield* request(WS_METHODS.projectsMutate, mutation);
});

export const createProject = Effect.fn("EnvironmentCommands.createProject")(function* (
  input: CreateProjectInput,
) {
  return yield* mutateProject({
    type: "project.create",
    commandId: yield* allocateCommandId(input),
    projectId: input.projectId,
    title: input.title,
    workspaceRoot: input.workspaceRoot,
    ...(input.createWorkspaceRootIfMissing === undefined
      ? {}
      : { createWorkspaceRootIfMissing: input.createWorkspaceRootIfMissing }),
    ...(input.defaultModelSelection === undefined
      ? {}
      : { defaultModelSelection: input.defaultModelSelection }),
    ...(input.scripts === undefined ? {} : { scripts: input.scripts }),
    ...(input.trackedFolders === undefined ? {} : { trackedFolders: input.trackedFolders }),
  });
});

export const updateProject = Effect.fn("EnvironmentCommands.updateProject")(function* (
  input: UpdateProjectInput,
) {
  return yield* mutateProject({
    type: "project.update",
    commandId: yield* allocateCommandId(input),
    projectId: input.projectId,
    ...(input.title === undefined ? {} : { title: input.title }),
    ...(input.workspaceRoot === undefined ? {} : { workspaceRoot: input.workspaceRoot }),
    ...(input.defaultModelSelection === undefined
      ? {}
      : { defaultModelSelection: input.defaultModelSelection }),
    ...(input.autoPull === undefined ? {} : { autoPull: input.autoPull }),
    ...(input.projectIcon === undefined ? {} : { projectIcon: input.projectIcon }),
    ...(input.faviconPath === undefined ? {} : { faviconPath: input.faviconPath }),
    ...(input.defaultThreadEnvMode === undefined
      ? {}
      : { defaultThreadEnvMode: input.defaultThreadEnvMode }),
    ...(input.scripts === undefined ? {} : { scripts: input.scripts }),
    ...(input.trackedFolders === undefined ? {} : { trackedFolders: input.trackedFolders }),
    ...(input.trackFolders === undefined ? {} : { trackFolders: input.trackFolders }),
    ...(input.untrackFolders === undefined ? {} : { untrackFolders: input.untrackFolders }),
    ...(input.pinned === undefined ? {} : { pinned: input.pinned }),
    ...(input.archived === undefined ? {} : { archived: input.archived }),
  });
});

export const deleteProject = Effect.fn("EnvironmentCommands.deleteProject")(function* (
  input: DeleteProjectInput,
) {
  return yield* mutateProject({
    type: "project.delete",
    commandId: yield* allocateCommandId(input),
    projectId: input.projectId,
    ...(input.force === undefined ? {} : { force: input.force }),
  });
});

export const createThread = Effect.fn("EnvironmentCommands.createThread")(function* (
  input: CreateThreadInput,
) {
  return yield* dispatch({
    type: "thread.create",
    commandId: yield* allocateCommandId(input),
    createdBy: "user",
    creationSource: input.creationSource ?? "web",
    threadId: input.threadId,
    projectId: input.projectId,
    title: input.title,
    modelSelection: input.modelSelection,
    runtimeMode: input.runtimeMode,
    interactionMode: input.interactionMode,
    branch: input.branch,
    worktreePath: input.worktreePath,
  });
});

function simpleThreadCommand(
  type:
    | "thread.archive"
    | "thread.unarchive"
    | "thread.settle"
    | "thread.pin"
    | "thread.unpin"
    | "thread.guest-share.close",
  input: ThreadCommandInput,
) {
  return allocateCommandId(input).pipe(
    Effect.flatMap((commandId) => dispatch({ type, commandId, threadId: input.threadId })),
  );
}

export const deleteThread = Effect.fn("EnvironmentCommands.deleteThread")(function* (
  input: DeleteThreadInput,
) {
  return yield* dispatch({
    type: "thread.delete",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    ...(input.onlyIfUnused === undefined ? {} : { onlyIfUnused: input.onlyIfUnused }),
  });
});

export type CloseGuestShareInput = ThreadCommandInput;
export const closeGuestShare = Effect.fn("EnvironmentCommands.closeGuestShare")(function* (
  input: CloseGuestShareInput,
) {
  return yield* simpleThreadCommand("thread.guest-share.close", input);
});

export interface ResolveGuestMessageInput extends ThreadCommandInput {
  readonly guestMessageId: GuestMessageId;
  readonly decision: "send" | "dismiss";
  readonly creationSource?: "web" | "mobile";
}
/** Send runs the guest's text as a normal turn; the server supplies the text, not the client. */
export const resolveGuestMessage = Effect.fn("EnvironmentCommands.resolveGuestMessage")(function* (
  input: ResolveGuestMessageInput,
) {
  const commandId = yield* allocateCommandId(input);
  if (input.decision === "dismiss") {
    return yield* dispatch({
      type: "thread.guest-message.dismiss",
      commandId,
      threadId: input.threadId,
      guestMessageId: input.guestMessageId,
    });
  }
  return yield* dispatch({
    type: "message.dispatch",
    commandId,
    threadId: input.threadId,
    messageId: MessageId.make(commandId),
    guestMessageId: input.guestMessageId,
    text: "",
    attachments: [],
    dispatchMode: { type: "queue_after_active" },
    createdBy: "user",
    creationSource: input.creationSource ?? "web",
  });
});

export const archiveThread = Effect.fn("EnvironmentCommands.archiveThread")(function* (
  input: ArchiveThreadInput,
) {
  return yield* simpleThreadCommand("thread.archive", input);
});

export const unarchiveThread = Effect.fn("EnvironmentCommands.unarchiveThread")(function* (
  input: UnarchiveThreadInput,
) {
  return yield* simpleThreadCommand("thread.unarchive", input);
});

export const settleThread = Effect.fn("EnvironmentCommands.settleThread")(function* (
  input: SettleThreadInput,
) {
  return yield* simpleThreadCommand("thread.settle", input);
});

export const pinThread = Effect.fn("EnvironmentCommands.pinThread")(function* (
  input: PinThreadInput,
) {
  const commandId = yield* allocateCommandId(input);
  return yield* dispatch({
    type: "thread.pin",
    commandId,
    threadId: input.threadId,
    ...(input.orderKey === undefined ? {} : { orderKey: input.orderKey }),
  });
});

export interface SetThreadTagInput extends ThreadCommandInput {
  readonly tag: string;
  readonly tagged: boolean;
}

export const setThreadTag = Effect.fn("EnvironmentCommands.setThreadTag")(function* (
  input: SetThreadTagInput,
) {
  return yield* dispatch({
    type: "thread.tag.set",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    tag: input.tag,
    tagged: input.tagged,
  });
});

export interface SetThreadAutoSettleInput extends ThreadCommandInput {
  readonly enabled: boolean;
}
export const setThreadAutoSettle = Effect.fn("EnvironmentCommands.setThreadAutoSettle")(function* (
  input: SetThreadAutoSettleInput,
) {
  return yield* dispatch({
    type: "thread.auto-settle.set",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    enabled: input.enabled,
  });
});

export const reorderPinnedThread = Effect.fn("EnvironmentCommands.reorderPinnedThread")(function* (
  input: ReorderPinnedThreadInput,
) {
  const commandId = yield* allocateCommandId(input);
  return yield* dispatch({
    type: "thread.pin.reorder",
    commandId,
    threadId: input.threadId,
    orderKey: input.orderKey,
  });
});

export const reorderActiveThread = Effect.fn("EnvironmentCommands.reorderActiveThread")(function* (
  input: ReorderActiveThreadInput,
) {
  return yield* dispatch({
    type: "thread.active.reorder",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    orderKey: input.orderKey,
  });
});

export const unpinThread = Effect.fn("EnvironmentCommands.unpinThread")(function* (
  input: UnpinThreadInput,
) {
  return yield* simpleThreadCommand("thread.unpin", input);
});

export const unsettleThread = Effect.fn("EnvironmentCommands.unsettleThread")(function* (
  input: UnsettleThreadInput,
) {
  return yield* dispatch({
    type: "thread.unsettle",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    reason: input.reason,
    ...(input.restoreUnsettledAt === undefined
      ? {}
      : { restoreUnsettledAt: input.restoreUnsettledAt }),
  });
});

export const snoozeThread = Effect.fn("EnvironmentCommands.snoozeThread")(function* (
  input: SnoozeThreadInput,
) {
  return yield* dispatch({
    type: "thread.snooze",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    snoozedUntil: input.snoozedUntil,
  });
});

export const unsnoozeThread = Effect.fn("EnvironmentCommands.unsnoozeThread")(function* (
  input: UnsnoozeThreadInput,
) {
  return yield* dispatch({
    type: "thread.unsnooze",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    reason: input.reason,
  });
});

export const visitThread = Effect.fn("EnvironmentCommands.visitThread")(function* (
  input: VisitThreadInput,
) {
  return yield* dispatch({
    type: "thread.visit",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    visitedAt: input.visitedAt,
    ...(input.opened ? { opened: true } : {}),
    ...(input.searchQuery ? { searchQuery: input.searchQuery } : {}),
  });
});

export const markThreadUnread = Effect.fn("EnvironmentCommands.markThreadUnread")(function* (
  input: MarkThreadUnreadInput,
) {
  return yield* dispatch({
    type: "thread.mark-unread",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
  });
});

export const updateThreadMetadata = Effect.fn("EnvironmentCommands.updateThreadMetadata")(
  function* (input: UpdateThreadMetadataInput) {
    const commandId = yield* allocateCommandId(input);
    let result = null;
    if (
      input.title !== undefined ||
      input.branch !== undefined ||
      input.worktreePath !== undefined ||
      input.regenerateTitle !== undefined ||
      input.linkedPullRequest !== undefined ||
      input.limitRecovery !== undefined
    ) {
      result = yield* dispatch({
        type: "thread.metadata.update",
        ...(input.limitRecovery === undefined ? {} : { limitRecovery: input.limitRecovery }),
        commandId,
        threadId: input.threadId,
        ...(input.title === undefined ? {} : { title: input.title }),
        ...(input.branch === undefined ? {} : { branch: input.branch }),
        ...(input.worktreePath === undefined ? {} : { worktreePath: input.worktreePath }),
        ...(input.expectedEmpty === true ? { expectedEmpty: true } : {}),
        ...(input.regenerateTitle === undefined ? {} : { regenerateTitle: input.regenerateTitle }),
        ...(input.linkedPullRequest === undefined
          ? {}
          : { linkedPullRequest: input.linkedPullRequest }),
      });
    }
    if (input.modelSelection !== undefined) {
      result = yield* dispatch({
        type: "thread.model-selection.set",
        commandId: result === null ? commandId : CommandId.make(`${commandId}:model-selection`),
        threadId: input.threadId,
        modelSelection: input.modelSelection,
      });
    }
    return result ?? { sequence: 0 };
  },
);

export const setThreadRuntimeMode = Effect.fn("EnvironmentCommands.setThreadRuntimeMode")(
  function* (input: SetThreadRuntimeModeInput) {
    return yield* dispatch({
      type: "thread.runtime-mode.set",
      commandId: yield* allocateCommandId(input),
      threadId: input.threadId,
      runtimeMode: input.runtimeMode,
    });
  },
);

export const setThreadInteractionMode = Effect.fn("EnvironmentCommands.setThreadInteractionMode")(
  function* (input: SetThreadInteractionModeInput) {
    return yield* dispatch({
      type: "thread.interaction-mode.set",
      commandId: yield* allocateCommandId(input),
      threadId: input.threadId,
      interactionMode: input.interactionMode,
    });
  },
);

// Servers without native resume dispatch command.text verbatim; newer ones clear
// it when manualContinuationOfRunId is set.
const MANUAL_CONTINUATION_FALLBACK_TEXT = "Continue where you left off.";

export const startThreadTurn = Effect.fn("EnvironmentCommands.startThreadTurn")(function* (
  input: StartThreadTurnInput,
) {
  const commandId = yield* allocateCommandId(input);
  if (input.bootstrap?.prepareWorktree?.requireWorktree) {
    return yield* new OrchestrationV2DispatchCommandError({
      commandId,
      commandType: "message.dispatch",
      ...translatableMessage(msg("This turn requires an isolated worktree, which is unavailable.")),
    });
  }
  const supervisor = yield* EnvironmentSupervisor.EnvironmentSupervisor;
  const identity = {
    environmentId: supervisor.target.environmentId,
    threadId: input.threadId,
    messageId: input.message.messageId,
    commandId,
    mode: input.dispatchMode ?? "auto",
    attachmentCount: input.message.attachments.length,
  };
  let dispatchMode: Extract<OrchestrationV2Command, { type: "message.dispatch" }>["dispatchMode"];
  if (identity.mode === "steer" || identity.mode === "restart") {
    if (input.targetRunId === undefined) {
      return yield* new OrchestrationV2DispatchCommandError({
        commandId,
        commandType: "message.dispatch",
        ...translatableMessage(msg("No active run was selected for this follow-up.")),
      });
    }
    dispatchMode = {
      type: identity.mode === "steer" ? "steer_active" : "restart_active",
      targetRunId: input.targetRunId,
    };
  } else {
    dispatchMode =
      identity.mode === "queue" ? { type: "queue_after_active" } : { type: "start_immediately" };
  }
  recordSendEvent({ ...identity, stage: "prepare" });
  const attachments = yield* persistAttachments(
    input.threadId,
    input.message.messageId,
    input.message.attachments,
  ).pipe(
    Effect.onExit((exit) =>
      Effect.sync(() => {
        if (Exit.isFailure(exit))
          recordSendEvent({
            ...identity,
            stage: "prepare_failed",
            reason: failureReason(exit.cause),
          });
      }),
    ),
  );
  const context = remapComposerContextAttachments(
    input.message.context,
    input.message.attachments,
    attachments,
  );
  const resend = input.resendAfterSocketLoss === true;
  const bootstrap = input.bootstrap?.createThread;
  if (bootstrap !== undefined) {
    const creation = createThread({
      ...bootstrap,
      title: input.titleSeed ?? bootstrap.title,
      threadId: input.threadId,
      commandId: CommandId.make(`${commandId}:create`),
      creationSource: input.creationSource ?? "web",
      branch: null,
    });
    yield* sendWithTimeout(creation, resend, identity, "bootstrap");
    const initialTags = input.bootstrap?.initialTags;
    if (initialTags && initialTags.length > 0) {
      const seenTags = new Set<string>();
      for (const rawTag of initialTags) {
        const trimmed = rawTag.trim();
        if (!trimmed || seenTags.has(trimmed)) continue;
        seenTags.add(trimmed);
        yield* setThreadTag({
          threadId: input.threadId,
          commandId: CommandId.make(`${commandId}:tag:${trimmed}`),
          tag: trimmed,
          tagged: true,
        }).pipe(Effect.catchCause(() => Effect.void));
      }
    }
    const initialSkillOverrides = input.bootstrap?.initialSkillOverrides;
    if (initialSkillOverrides && Object.keys(initialSkillOverrides).length > 0) {
      yield* requestGuarded(WS_METHODS.skillsSetThread, {
        threadId: input.threadId,
        overrides: { ...initialSkillOverrides },
      }).pipe(Effect.catchCause(() => Effect.void));
    }
  }

  const dispatchMessage = (
    command: Extract<OrchestrationV2Command, { type: "message.dispatch" }>,
  ) => sendWithTimeout(dispatch(command), resend, identity, "dispatch");
  const requestedMode = identity.mode;
  if (requestedMode === "start") {
    return yield* dispatchMessage({
      type: "message.dispatch",
      commandId,
      createdBy: "user",
      creationSource: input.creationSource ?? "web",
      threadId: input.threadId,
      messageId: input.message.messageId,
      ...(input.manualContinuationOfRunId === undefined
        ? {}
        : {
            manualContinuationOfRunId: input.manualContinuationOfRunId,
            resumeQueueOnCompletion: input.resumeQueueOnCompletion === true,
          }),
      text:
        input.manualContinuationOfRunId !== undefined &&
        input.message.text.trim().length === 0 &&
        attachments.length === 0
          ? MANUAL_CONTINUATION_FALLBACK_TEXT
          : input.message.text,
      ...(context ? { context } : {}),
      ...(input.message.idleCompaction === undefined
        ? {}
        : { idleCompaction: input.message.idleCompaction }),
      attachments,
      ...(input.modelSelection === undefined ? {} : { modelSelection: input.modelSelection }),
      ...(input.sourceProposedPlan === undefined
        ? {}
        : { sourcePlanRef: input.sourceProposedPlan }),
      ...(input.freshContext ? { freshContext: true } : {}),
      dispatchMode: { type: "start_immediately" },
    });
  }

  return yield* dispatchMessage({
    type: "message.dispatch",
    commandId,
    createdBy: "user",
    creationSource: input.creationSource ?? "web",
    threadId: input.threadId,
    messageId: input.message.messageId,
    text: input.message.text,
    ...(context ? { context } : {}),
    ...(input.message.idleCompaction === undefined
      ? {}
      : { idleCompaction: input.message.idleCompaction }),
    attachments,
    ...(input.titleSeed === undefined ? {} : { titleSeed: input.titleSeed }),
    ...(input.modelSelection === undefined ? {} : { modelSelection: input.modelSelection }),
    ...(input.sourceProposedPlan === undefined ? {} : { sourcePlanRef: input.sourceProposedPlan }),
    ...(input.freshContext ? { freshContext: true } : {}),
    ...(requestedMode === "auto" ? { deliveryIntent: requestedMode } : {}),
    dispatchMode,
  });
});

export const interruptThreadTurn = Effect.fn("EnvironmentCommands.interruptThreadTurn")(function* (
  input: InterruptThreadTurnInput,
) {
  let threadId = input.threadId;
  if (input.subagentId !== undefined) {
    const projection = yield* getProjection(input.threadId);
    const subagent = projection.subagents.find((agent) => agent.id === input.subagentId);
    if (subagent?.origin === "app_owned" && subagent.childThreadId !== null) {
      // The parent ends the task even when its child lost track of it. Older
      // servers reject this for app-owned tasks, so the child stop below still runs.
      if (subagent.runId !== null) {
        yield* dispatch({
          type: "subagent.stop",
          commandId: yield* allocateCommandId({}),
          threadId: input.threadId,
          runId: subagent.runId,
          subagentId: subagent.id,
        }).pipe(Effect.ignore);
      }
      threadId = subagent.childThreadId;
    } else {
      const commandId = yield* allocateCommandId(input);
      if (
        subagent?.runId == null ||
        subagent.threadId !== input.threadId ||
        (subagent.origin === "provider_native" &&
          subagent.childThreadId === null &&
          (subagent.canStop !== true || subagent.status !== "running"))
      ) {
        return yield* new OrchestrationV2DispatchCommandError({
          commandId,
          commandType: "subagent.stop",
          ...translatableMessage(msg("Could not stop subagent")),
        });
      }
      return yield* dispatch({
        type: "subagent.stop",
        commandId,
        threadId: input.threadId,
        runId: subagent.runId,
        subagentId: subagent.id,
      });
    }
  }
  // A run named by the caller belongs to the parent, not the rerouted child.
  let runId =
    threadId === input.threadId ? (input.runId ?? (input.turnId as RunId | undefined)) : undefined;
  if (runId === undefined) {
    const config = yield* getInitialServerConfig();
    if (config.environment.capabilities.threadStop === true) {
      // A paginated projection can omit commands still running from earlier turns.
      return yield* dispatch({
        type: "thread.stop",
        commandId: yield* allocateCommandId(input),
        threadId,
      });
    }
  }
  if (runId === undefined) {
    const projection = yield* getProjection(threadId);
    runId = projection.runs.findLast(
      (run) =>
        run.status === "preparing" ||
        run.status === "starting" ||
        run.status === "running" ||
        run.status === "waiting",
    )?.id;
    if (runId === undefined) {
      const latestRun = projection.runs.at(-1);
      if (
        derivePendingBackgroundWork({
          latestRun,
          providerThreads: projection.providerThreads,
          turnItems: projection.turnItems,
          activeProviderThreadId: projection.thread.activeProviderThreadId,
          runs: projection.runs,
        }).length > 0
      ) {
        runId = latestRun?.id;
      }
    }
    if (runId === undefined) {
      let result = { sequence: 0 };
      for (const link of visibleThreadPullRequests(projection.thread.pullRequests ?? [])) {
        if (link.watch === undefined) continue;
        result = yield* dispatch({
          type: "thread.pull-request.watch",
          commandId: yield* allocateCommandId(result.sequence === 0 ? input : {}),
          threadId,
          host: link.host,
          repository: link.repository,
          number: link.number,
          watching: false,
        });
      }
      return result;
    }
  }
  if (runId === undefined) return { sequence: 0 };
  return yield* dispatch({
    type: "run.interrupt",
    commandId: yield* allocateCommandId(input),
    threadId,
    runId,
    holdQueue: true,
  });
});

export const respondToThreadApproval = Effect.fn("EnvironmentCommands.respondToThreadApproval")(
  function* (input: RespondToThreadApprovalInput) {
    return yield* dispatch({
      type: "runtime-request.respond",
      commandId: yield* allocateCommandId(input),
      threadId: input.threadId,
      requestId: input.requestId,
      decision: input.decision,
      ...(input.feedback === undefined ? {} : { feedback: input.feedback }),
    });
  },
);

export const respondToThreadUserInput = Effect.fn("EnvironmentCommands.respondToThreadUserInput")(
  function* (input: RespondToThreadUserInputInput) {
    return yield* dispatch({
      type: "runtime-request.respond",
      commandId: yield* allocateCommandId(input),
      threadId: input.threadId,
      requestId: input.requestId,
      answers: input.answers,
      ...(input.attachmentsByQuestionId === undefined
        ? {}
        : { attachmentsByQuestionId: input.attachmentsByQuestionId }),
    });
  },
);

export const dismissThreadUserInput = Effect.fn("EnvironmentCommands.dismissThreadUserInput")(
  function* (input: DismissThreadUserInputInput) {
    return yield* dispatch({
      type: "thread.user-input.dismiss",
      commandId: yield* allocateCommandId(input),
      threadId: input.threadId,
      requestId: input.requestId,
    });
  },
);

export const revertThreadCheckpoint = Effect.fn("EnvironmentCommands.revertThreadCheckpoint")(
  function* (input: RevertThreadCheckpointInput) {
    if (input.checkpointId !== undefined && input.scopeId !== undefined) {
      return yield* dispatch({
        type: "checkpoint.rollback",
        ...(input.restoreFiles === undefined ? {} : { restoreFiles: input.restoreFiles }),
        commandId: yield* allocateCommandId(input),
        threadId: input.threadId,
        scopeId: CheckpointScopeId.make(input.scopeId),
        checkpointId: CheckpointId.make(input.checkpointId),
      });
    }
    const projection = yield* getProjection(input.threadId);
    // A tracked repository's baseline also sits at ordinal zero; it follows the thread's rewind.
    const repositoryScopeIds = repositoryCheckpointScopeIds(projection.checkpointScopes);
    const checkpoint =
      projection.checkpoints.find(
        (candidate) => candidate.id === input.checkpointId && candidate.scopeId === input.scopeId,
      ) ??
      projection.checkpoints.findLast(
        (candidate) =>
          !repositoryScopeIds.has(candidate.scopeId) &&
          (input.turnCount === 0
            ? candidate.ordinalWithinScope === 0 && candidate.appRunOrdinal === null
            : candidate.appRunOrdinal === input.turnCount),
      );
    if (
      checkpoint === undefined ||
      // Missing or failed snapshots support conversation rewind only.
      (checkpoint.status !== "ready" &&
        !(input.restoreFiles === false && checkpoint.status !== "stale"))
    ) {
      const target =
        input.checkpointId === undefined
          ? `run ordinal ${input.turnCount ?? "unknown"}`
          : `checkpoint ${input.checkpointId}`;
      return yield* new OrchestrationV2CheckpointUnavailableError({
        threadId: input.threadId,
        target,
      });
    }
    return yield* dispatch({
      type: "checkpoint.rollback",
      ...(input.restoreFiles === undefined ? {} : { restoreFiles: input.restoreFiles }),
      commandId: yield* allocateCommandId(input),
      threadId: input.threadId,
      scopeId: checkpoint.scopeId,
      checkpointId: checkpoint.id,
    });
  },
);

export const stopThreadSession = Effect.fn("EnvironmentCommands.stopThreadSession")(function* (
  input: StopThreadSessionInput,
) {
  const projection = yield* getProjection(input.threadId);
  const commandId = yield* allocateCommandId(input);
  let result = { sequence: 0 };
  for (const session of projection.providerSessions) {
    result = yield* dispatch({
      type: "provider-session.detach",
      commandId: CommandId.make(`${commandId}:detach:${session.id}`),
      threadId: input.threadId,
      providerSessionId: session.id,
      reason: "client-requested",
    });
  }
  return result;
});

export const forkThreadFromRun = Effect.fn("EnvironmentCommands.forkThreadFromRun")(function* (
  input: ForkThreadFromRunInput,
) {
  return yield* dispatch({
    type: "thread.fork",
    commandId: yield* allocateCommandId(input),
    createdBy: "user",
    creationSource: input.creationSource ?? "web",
    sourceThreadId: input.sourceThreadId,
    targetThreadId: input.targetThreadId,
    sourcePoint: { type: "run", runId: input.runId },
    ...(input.title === undefined ? {} : { title: input.title }),
  });
});

/** Forks the thread's latest stable point into a hidden side chat; works while it runs. */
export const forkSideChat = Effect.fn("EnvironmentCommands.forkSideChat")(function* (
  input: ForkSideChatInput,
) {
  return yield* dispatch({
    type: "thread.fork",
    commandId: yield* allocateCommandId(input),
    createdBy: "user",
    creationSource: input.creationSource ?? "web",
    sourceThreadId: input.sourceThreadId,
    targetThreadId: input.targetThreadId,
    sourcePoint: { type: "latest_stable" },
    sideChat: true,
    ...(input.title === undefined ? {} : { title: input.title }),
  });
});

export const mergeThreadBack = Effect.fn("EnvironmentCommands.mergeThreadBack")(function* (
  input: MergeThreadBackInput,
) {
  return yield* dispatch({
    type: "thread.merge_back",
    commandId: yield* allocateCommandId(input),
    createdBy: "user",
    creationSource: input.creationSource ?? "web",
    sourceThreadId: input.sourceThreadId,
    targetThreadId: input.targetThreadId,
    sourcePoint: { type: "run", runId: input.runId },
  });
});

export const resumeThreadQueue = Effect.fn("EnvironmentCommands.resumeThreadQueue")(function* (
  input: ResumeThreadQueueInput,
) {
  return yield* dispatch({
    ...(input.runId === undefined
      ? { type: "queue.resume" as const, queueOnly: true }
      : { type: "queued-run.start" as const, runId: input.runId }),
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
  });
});

export const promoteQueuedRun = Effect.fn("EnvironmentCommands.promoteQueuedRun")(function* (
  input: PromoteQueuedRunInput,
) {
  const supervisor = yield* EnvironmentSupervisor.EnvironmentSupervisor;
  const environmentId = supervisor.target.environmentId;
  const cache = yield* Effect.serviceOption(EnvironmentCacheStore);
  const store = Option.getOrUndefined(cache)?.queuedPromotions;
  if (!store)
    return yield* new EnvironmentRpcUnavailableError({
      environmentId,
      ...translatableMessage(msg("Could not save queued message delivery state.")),
    });
  const { entry, retry } = yield* preparePromotion(store, environmentId, {
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    queuedRunId: input.queuedRunId,
    targetRunId: input.targetRunId,
    messageId: input.messageId,
  });
  const { commandId, threadId, queuedRunId, targetRunId } = entry;
  const forget = forgetPromotion(store, environmentId, entry);
  const read = getProjection(threadId).pipe(Effect.timeout("5 seconds"));
  if (retry) {
    const projection = yield* read;
    const outcome = promotionOutcome(entry, projection);
    if (outcome !== "unknown") yield* forget;
    const same = input.messageId === entry.messageId && input.targetRunId === targetRunId;
    if (same && outcome === "confirmed") return;
    const target = projection.runs.find((run) => run.id === targetRunId);
    const queued = projection.runs.find((run) => run.id === queuedRunId);
    const targetActive =
      target?.status === "running" ||
      target?.status === "starting" ||
      target?.status === "preparing";
    if (
      !same ||
      projection.thread.id !== threadId ||
      queued?.status !== "queued" ||
      queued.userMessageId !== entry.messageId ||
      !targetActive
    ) {
      // Retire a known ended target only after refusing this retry. A missing
      // target alone could be a bounded projection, so keep its original ID.
      if (
        projection.thread.id === threadId &&
        outcome === "unknown" &&
        target &&
        !targetActive &&
        target.status !== "waiting"
      )
        yield* forget;
      return yield* new OrchestrationV2DispatchCommandError({
        commandId,
        commandType: "queued-message.promote-to-steer",
        ...translatableMessage(msg("The queued message or its target turn has changed.")),
      });
    }
  }
  const watcher = watchPromotion(environmentId, entry);
  return yield* Effect.gen(function* () {
    const exit = yield* Effect.exit(
      dispatch({
        type: "queued-message.promote-to-steer",
        commandId,
        threadId,
        queuedRunId,
        targetRunId,
      }).pipe(Effect.timeout(MESSAGE_DISPATCH_TIMEOUT)),
    );
    if (Exit.isSuccess(exit)) {
      yield* forget;
      return exit.value;
    }
    const reason = failureReason(exit.cause);
    if (reason === "refused" || reason === "denied") {
      yield* forget;
      return yield* exit;
    }
    if (watcher.confirmed()) return;
    const projection = yield* Effect.option(read);
    const outcome = Option.isSome(projection)
      ? promotionOutcome(entry, projection.value)
      : "unknown";
    if (outcome !== "unknown") yield* forget;
    if (watcher.confirmed() || outcome === "confirmed") return;
    return yield* exit;
  }).pipe(Effect.ensuring(Effect.sync(watcher.close)));
});

export const cancelQueuedRun = Effect.fn("EnvironmentCommands.cancelQueuedRun")(function* (
  input: CancelQueuedRunInput,
) {
  return yield* dispatch({
    type: "queued-run.cancel",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    runId: input.runId,
  });
});

export const retryWorkspacePreparation = Effect.fn("EnvironmentCommands.retryWorkspacePreparation")(
  function* (input: RetryWorkspacePreparationInput) {
    return yield* dispatch({
      type: "prepared-run.retry",
      commandId: yield* allocateCommandId(input),
      threadId: input.threadId,
      runId: input.runId,
    });
  },
);

export const editQueuedRun = Effect.fn("EnvironmentCommands.editQueuedRun")(function* (
  input: EditQueuedRunInput,
) {
  const attachments =
    input.edit === undefined
      ? undefined
      : yield* persistAttachments(input.threadId, input.edit.messageId, input.edit.attachments);
  return yield* dispatch({
    type: "queued-run.edit",
    commandId: yield* allocateCommandId(input),
    threadId: input.threadId,
    runId: input.runId,
    text: input.text,
    ...(input.modelSelection ? { modelSelection: input.modelSelection } : {}),
    ...(attachments === undefined ? {} : { attachments }),
    ...(input.edit?.context && attachments
      ? {
          context: remapComposerContextAttachments(
            input.edit.context,
            input.edit.attachments,
            attachments,
          ),
        }
      : {}),
  });
});

export type LinkThreadPullRequestInput = Omit<
  Extract<OrchestrationV2Command, { type: "thread.pull-request.link" }>,
  "type" | "commandId"
> &
  CommandMetadata;
export type UnlinkThreadPullRequestInput = Omit<
  Extract<OrchestrationV2Command, { type: "thread.pull-request.unlink" }>,
  "type" | "commandId"
> &
  CommandMetadata;
export const linkThreadPullRequest = Effect.fn("EnvironmentCommands.linkThreadPullRequest")(
  function* (input: LinkThreadPullRequestInput) {
    return yield* dispatch({
      ...input,
      type: "thread.pull-request.link",
      commandId: yield* allocateCommandId(input),
    });
  },
);
export type LinkThreadIssueInput = Omit<
  Extract<OrchestrationV2Command, { type: "thread.issue.link" }>,
  "type" | "commandId"
> &
  CommandMetadata;
export type UnlinkThreadIssueInput = Omit<
  Extract<OrchestrationV2Command, { type: "thread.issue.unlink" }>,
  "type" | "commandId"
> &
  CommandMetadata;
export const linkThreadIssue = Effect.fn("EnvironmentCommands.linkThreadIssue")(function* (
  input: LinkThreadIssueInput,
) {
  return yield* dispatch({
    ...input,
    type: "thread.issue.link",
    commandId: yield* allocateCommandId(input),
  });
});
export const unlinkThreadIssue = Effect.fn("EnvironmentCommands.unlinkThreadIssue")(function* (
  input: UnlinkThreadIssueInput,
) {
  return yield* dispatch({
    ...input,
    type: "thread.issue.unlink",
    commandId: yield* allocateCommandId(input),
  });
});
export type WatchThreadPullRequestInput = Omit<
  Extract<OrchestrationV2Command, { type: "thread.pull-request.watch" }>,
  "type" | "commandId"
> &
  CommandMetadata;
export const watchThreadPullRequest = Effect.fn("EnvironmentCommands.watchThreadPullRequest")(
  function* (input: WatchThreadPullRequestInput) {
    return yield* dispatch({
      ...input,
      type: "thread.pull-request.watch",
      commandId: yield* allocateCommandId(input),
    });
  },
);
export const unlinkThreadPullRequest = Effect.fn("EnvironmentCommands.unlinkThreadPullRequest")(
  function* (input: UnlinkThreadPullRequestInput) {
    return yield* dispatch({
      ...input,
      type: "thread.pull-request.unlink",
      commandId: yield* allocateCommandId(input),
    });
  },
);

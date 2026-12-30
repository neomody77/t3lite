import type { MessageId, ThreadId } from "@t3tools/contracts";
import { type SetStateAction, useLayoutEffect, useMemo, useSyncExternalStore } from "react";
import type { ChatMessage } from "../../types";
import { collectUserMessageBlobPreviewUrls } from "../ChatView.logic";

/**
 * Messages shown before the server echoes them. An echoed message leaves `messages` in the
 * render its echo arrives, so it never reappears even if the server later drops its row. Its blob
 * previews stay in `handoff` until the server URLs are ready (see useAttachmentPreviewHandoff).
 */
export interface OptimisticUserMessages {
  readonly threadId: ThreadId;
  readonly messages: (ChatMessage & { readonly dispatchAccepted?: boolean })[];
  readonly handoff: Readonly<Record<string, ReadonlyArray<string>>>;
}

export function latestSavedUserMessageId(
  timeline: ReadonlyArray<Pick<ChatMessage, "id" | "role">>,
  optimistic: OptimisticUserMessages["messages"],
  echoed: ReadonlySet<MessageId>,
) {
  const latest = timeline.findLast((message) => message.role === "user");
  if (!latest) return null;
  return echoed.has(latest.id) ||
    optimistic.some((message) => message.id === latest.id && message.dispatchAccepted)
    ? latest.id
    : null;
}

export function emptyOptimisticUserMessages(threadId: ThreadId): OptimisticUserMessages {
  return { threadId, messages: [], handoff: {} };
}

/**
 * The view's state for `threadId`: the previous thread's messages are released when the thread
 * changes, and acknowledged messages are moved out of `messages`. Returns `state` when nothing changes.
 */
export function reconcileOptimisticUserMessages(
  state: OptimisticUserMessages,
  threadId: ThreadId,
  acknowledgedIds: ReadonlySet<MessageId>,
): OptimisticUserMessages {
  if (state.threadId !== threadId) return emptyOptimisticUserMessages(threadId);
  if (!state.messages.some((message) => acknowledgedIds.has(message.id))) return state;
  const messages: OptimisticUserMessages["messages"] = [];
  const handoff: Record<string, ReadonlyArray<string>> = { ...state.handoff };
  for (const message of state.messages) {
    if (!acknowledgedIds.has(message.id)) {
      messages.push(message);
      continue;
    }
    const previewUrls = collectUserMessageBlobPreviewUrls(message);
    if (previewUrls.length > 0) handoff[message.id] = previewUrls;
  }
  return { ...state, messages, handoff };
}

/** Applies a send-path update. An update for a thread the view has since left is dropped. */
export function applyOptimisticUserMessagesAction(
  state: OptimisticUserMessages,
  threadId: ThreadId,
  action: SetStateAction<ChatMessage[]>,
): OptimisticUserMessages {
  if (state.threadId !== threadId) return state;
  const next = typeof action === "function" ? action(state.messages) : action;
  const unchanged =
    next.length === state.messages.length &&
    next.every((message, index) => message === state.messages[index]);
  return unchanged ? state : { ...state, messages: next };
}

export function dropOptimisticHandoff(
  state: OptimisticUserMessages,
  threadId: ThreadId,
  messageId: MessageId,
): OptimisticUserMessages {
  if (state.threadId !== threadId || !(messageId in state.handoff)) return state;
  const { [messageId]: _released, ...handoff } = state.handoff;
  return { ...state, handoff };
}

/**
 * Blob previews a chat view owns per thread. Revocation cannot run in a state updater, so handlers
 * revoke here and leaving the thread revokes the rest. A handed-off preview still stands in for the
 * server's row, so releasing its message (a send failing after the ack) leaves it to the handoff.
 */
export interface OptimisticBlobPreviews {
  readonly track: (threadId: ThreadId, message: ChatMessage) => void;
  readonly handOff: (state: OptimisticUserMessages) => void;
  readonly revoke: (threadId: ThreadId, previewUrls: ReadonlyArray<string>) => void;
  readonly release: (threadId: ThreadId, message: ChatMessage) => void;
  readonly revokeThread: (threadId: ThreadId) => void;
}

export function createOptimisticBlobPreviews(): OptimisticBlobPreviews {
  const ownedByThread = new Map<ThreadId, Set<string>>();
  const handedOff = new Set<string>();
  const revoke = (threadId: ThreadId, previewUrls: ReadonlyArray<string>) => {
    const owned = ownedByThread.get(threadId);
    for (const previewUrl of previewUrls) {
      owned?.delete(previewUrl);
      handedOff.delete(previewUrl);
      if (typeof URL !== "undefined") URL.revokeObjectURL(previewUrl);
    }
  };
  return {
    track: (threadId, message) => {
      const previewUrls = collectUserMessageBlobPreviewUrls(message);
      if (previewUrls.length === 0) return;
      const owned = ownedByThread.get(threadId) ?? new Set<string>();
      for (const previewUrl of previewUrls) owned.add(previewUrl);
      ownedByThread.set(threadId, owned);
    },
    handOff: (state) => {
      for (const previewUrls of Object.values(state.handoff)) {
        for (const previewUrl of previewUrls) handedOff.add(previewUrl);
      }
    },
    revoke,
    release: (threadId, message) =>
      revoke(
        threadId,
        collectUserMessageBlobPreviewUrls(message).filter((url) => !handedOff.has(url)),
      ),
    revokeThread: (threadId) => {
      revoke(threadId, [...(ownedByThread.get(threadId) ?? [])]);
      ownedByThread.delete(threadId);
    },
  };
}

// Only live views and sends awaiting a server echo retain a thread. Async send handlers
// resolve the current entry by scoped key even if the initiating view has since gone away.
type Entry = {
  state: OptimisticUserMessages;
  listeners: Set<() => void>;
  previews: OptimisticBlobPreviews;
};
const threads = new Map<string, Entry>();

export function optimisticThread(key: string, threadId: ThreadId) {
  const empty = emptyOptimisticUserMessages(threadId);
  const snapshot = () => threads.get(key)?.state ?? empty;
  const entry = (): Entry => {
    const existing = threads.get(key);
    if (existing) return existing;
    const created = {
      state: empty,
      listeners: new Set<() => void>(),
      previews: createOptimisticBlobPreviews(),
    };
    threads.set(key, created);
    return created;
  };
  const clean = (current: Entry) => {
    if (current.listeners.size) return;
    for (const urls of Object.values(current.state.handoff))
      current.previews.revoke(threadId, urls);
    if (current.state.messages.length === 0) {
      current.previews.revokeThread(threadId);
      threads.delete(key);
    } else if (Object.keys(current.state.handoff).length) {
      current.state = { ...current.state, handoff: {} };
    }
  };
  const update = (action: SetStateAction<OptimisticUserMessages>) => {
    const before = snapshot();
    const next = typeof action === "function" ? action(before) : action;
    if (before === next) return;
    const current = entry();
    current.state = next;
    current.previews.handOff(next);
    clean(current);
    for (const notify of current.listeners) notify();
  };
  const setMessages = (action: SetStateAction<ChatMessage[]>) =>
    update((state) => applyOptimisticUserMessagesAction(state, threadId, action));
  return {
    snapshot,
    update,
    setMessages,
    subscribe(notify: () => void) {
      const current = entry();
      current.listeners.add(notify);
      return () => {
        current.listeners.delete(notify);
        clean(current);
      };
    },
    clear() {
      const current = threads.get(key);
      if (!current) return;
      current.previews.revokeThread(threadId);
      update(empty);
    },
    send(message: ChatMessage) {
      if (snapshot().messages.some((row) => row.id === message.id)) return;
      entry().previews.track(threadId, message);
      setMessages((messages) => [...messages, message]);
    },
    has(id: MessageId) {
      return snapshot().messages.some((row) => row.id === id);
    },
    accept(id: MessageId) {
      setMessages((messages) =>
        messages.map((row) => (row.id === id ? { ...row, dispatchAccepted: true } : row)),
      );
    },
    fail(message: ChatMessage) {
      if (!snapshot().messages.some((row) => row.id === message.id)) return;
      threads.get(key)?.previews.release(threadId, message);
      setMessages((messages) => messages.filter((row) => row.id !== message.id));
    },
    revoke: (id: ThreadId, urls: readonly string[]) => threads.get(key)?.previews.revoke(id, urls),
  };
}

export function useOptimisticUserMessages(
  key: string,
  threadId: ThreadId,
  echoed: ReadonlySet<MessageId>,
) {
  // oxlint-disable-next-line t3code/no-manual-memo -- resubscribing on each render would release the last view's attachment handoff
  const thread = useMemo(() => optimisticThread(key, threadId), [key, threadId]);
  const held = useSyncExternalStore(thread.subscribe, thread.snapshot);
  const state = reconcileOptimisticUserMessages(held, threadId, echoed);
  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- retire echoes only after the server projection commits
  useLayoutEffect(() => {
    if (state !== held)
      thread.update((latest) => reconcileOptimisticUserMessages(latest, threadId, echoed));
  }, [state, held, thread, threadId, echoed]);
  return { thread, state };
}

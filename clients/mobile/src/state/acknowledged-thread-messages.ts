import * as Option from "effect/Option";
import { Atom } from "effect/reactivity";
import { scopedThreadKey } from "../lib/scopedEntities";
import { appAtomRegistry } from "./atom-registry";
import type { AcknowledgedThreadMessage, QueuedThreadMessage } from "./thread-outbox-model";
import { environmentThreadDetails } from "./threads";

// A bounded snapshot can omit an echo forever if the user leaves the thread.
const echoTimeoutMs = 30 * 60 * 1000;
const expirations = new WeakMap<AcknowledgedThreadMessage, ReturnType<typeof setTimeout>>();

function sameMessage(a: QueuedThreadMessage, b: QueuedThreadMessage) {
  return (
    a.environmentId === b.environmentId && a.threadId === b.threadId && a.messageId === b.messageId
  );
}

export const acknowledgedThreadMessagesAtom = Atom.make<ReadonlyArray<AcknowledgedThreadMessage>>(
  [],
).pipe(Atom.keepAlive);

// Peeks at a thread only when something already has it in the registry: reading
// it through the registry would open a snapshot load and a live stream of its own.
function isEchoedInMountedThread(message: AcknowledgedThreadMessage): boolean {
  const stateAtom = environmentThreadDetails.stateAtom({
    environmentId: message.environmentId,
    threadId: message.threadId,
  });
  const node = appAtomRegistry.getNodes().get(stateAtom);
  if (node === undefined) return false;
  const loaded: Option.Option<Atom.Type<typeof stateAtom>> = node.valueOption();
  return Option.match(loaded, {
    onNone: () => false,
    onSome: (thread) =>
      thread.status === "deleted" ||
      (Option.getOrUndefined(thread.data)?.messages.some(
        (entry) => entry.id === message.messageId,
      ) ??
        false),
  });
}

function writeAcknowledgedThreadMessages(
  update: (
    current: ReadonlyArray<AcknowledgedThreadMessage>,
  ) => ReadonlyArray<AcknowledgedThreadMessage>,
) {
  const current = appAtomRegistry.get(acknowledgedThreadMessagesAtom);
  const next = update(current).filter((entry) => !isEchoedInMountedThread(entry));
  if (next.length === current.length && next.every((entry, index) => entry === current[index])) {
    return;
  }
  for (const entry of current) {
    if (!next.includes(entry)) clearTimeout(expirations.get(entry));
  }
  for (const entry of next) {
    if (current.includes(entry)) continue;
    expirations.set(
      entry,
      setTimeout(() => {
        writeAcknowledgedThreadMessages((rows) => rows.filter((row) => row !== entry));
      }, echoTimeoutMs),
    );
  }
  appAtomRegistry.set(acknowledgedThreadMessagesAtom, next);
}

export function retainAcknowledgedThreadMessage(message: AcknowledgedThreadMessage) {
  writeAcknowledgedThreadMessages((current) =>
    current.some((entry) => sameMessage(entry, message)) ? current : [...current, message],
  );
}

export function pruneCaughtUpAcknowledgedThreadMessages(
  threadKey: string,
  messages: ReadonlyArray<{ readonly id: string }> | undefined,
) {
  writeAcknowledgedThreadMessages((current) =>
    current.filter(
      (entry) =>
        scopedThreadKey(entry.environmentId, entry.threadId) !== threadKey ||
        !messages?.some((message) => message.id === entry.messageId),
    ),
  );
}

export function forgetAcknowledgedThreadMessage(message: QueuedThreadMessage) {
  writeAcknowledgedThreadMessages((current) =>
    current.filter((entry) => !sameMessage(entry, message)),
  );
}

type LabelRenameListener = (oldTag: string, newTag: string) => void;

const listeners = new Set<LabelRenameListener>();

export function subscribeThreadLabelRenamed(listener: LabelRenameListener): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function notifyThreadLabelRenamed(oldTag: string, newTag: string): void {
  for (const listener of listeners) {
    listener(oldTag, newTag);
  }
}

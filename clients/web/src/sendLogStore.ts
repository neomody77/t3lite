import { SEND_LOG_LIMIT, type SendLogEntry } from "@t3tools/client-runtime/operations/sendLog";

const storeName = "entries";

async function transact<T>(
  mode: IDBTransactionMode,
  run: (store: IDBObjectStore) => IDBRequest<T>,
) {
  const db = await new Promise<IDBDatabase>((resolve, reject) => {
    const open = indexedDB.open("t3code:send-log", 1);
    open.onupgradeneeded = () => open.result.createObjectStore(storeName, { autoIncrement: true });
    open.onerror = () => reject(open.error);
    open.onsuccess = () => resolve(open.result);
  });
  try {
    return await new Promise<T>((resolve, reject) => {
      const transaction = db.transaction(storeName, mode);
      transaction.onabort = () => reject(transaction.error);
      const request = run(transaction.objectStore(storeName));
      transaction.oncomplete = () => resolve(request.result);
    });
  } finally {
    db.close();
  }
}

export async function appendSendLog(entry: SendLogEntry) {
  await transact("readwrite", (store) => {
    const add = store.add(entry);
    // Generated keys stay monotonic across tabs and clears. Trim in the same transaction.
    add.onsuccess = () => {
      const cutoff = Number(add.result) - SEND_LOG_LIMIT;
      if (cutoff > 0) store.delete(IDBKeyRange.upperBound(cutoff));
    };
    return add;
  });
}

export function readSendLog(): Promise<SendLogEntry[]> {
  return transact("readonly", (store) => store.getAll());
}

export function clearSendLog() {
  return transact("readwrite", (store) => store.clear());
}

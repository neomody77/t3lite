// Keep File handles in IndexedDB. Reading a handle does not decode the image or
// materialize its bytes in JS, and a committed handle survives a failed send.
export const COMPOSER_DRAFT_STORAGE_KEY = "t3code:composer-drafts:v1";
const storeName = "images";
const writes = new WeakMap<File, Promise<string>>();
const restored = new Map<string, File>();

async function transact<T>(
  mode: IDBTransactionMode,
  run: (store: IDBObjectStore) => IDBRequest<T>,
) {
  const db = await new Promise<IDBDatabase>((resolve, reject) => {
    const open = indexedDB.open("t3code:composer-images", 1);
    open.onupgradeneeded = () => open.result.createObjectStore(storeName);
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

export function persistImageFile(file: File): Promise<string> {
  const writing = writes.get(file);
  if (writing) {
    // A tab may outlive browser eviction or another tab's cleanup. Reconfirm
    // the handle before staging, without reading the image into memory.
    return writing.then(async (key) => {
      if ((await transact("readonly", (store) => store.getKey(key))) !== key) {
        await transact("readwrite", (store) => store.put(file, key));
      }
      return key;
    });
  }
  const key = `${Date.now()}:${crypto.getRandomValues(new Uint32Array(4)).join("-")}`;
  const write = transact("readwrite", (store) => store.put(file, key))
    .then(() => key)
    .catch((error: unknown) => {
      writes.delete(file);
      throw error;
    });
  writes.set(file, write);
  return write;
}

export function restoredImageFile(key: string) {
  return restored.get(key);
}

// Zustand hydrates synchronously on import. Resolve only referenced handles before
// importing the store, including drafts waiting for acknowledgement after a reload.
export async function prepareComposerImageFiles() {
  let text: string;
  try {
    if (typeof indexedDB === "undefined") return;
    text = localStorage.getItem(COMPOSER_DRAFT_STORAGE_KEY) ?? "";
  } catch {
    return;
  }
  const keys = new Set<string>();
  for (const match of text.matchAll(/"fileKey"\s*:\s*"(\d+:[0-9-]+)"/g)) {
    if (match[1]) keys.add(match[1]);
  }
  if (keys.size) {
    await transact("readonly", (store) => {
      for (const key of keys) {
        const request = store.get(key);
        request.onsuccess = () => {
          if (request.result instanceof File) {
            restored.set(key, request.result);
            writes.set(request.result, Promise.resolve(key));
          }
        };
      }
      return store.count();
    }).catch((error: unknown) => console.warn("Could not restore composer images", error));
  }
  // Leave newly written files alone while another tab may be staging its metadata.
  void transact("readwrite", (store) => {
    const request = store.openKeyCursor(IDBKeyRange.upperBound(`${Date.now() - 86400000}:`));
    request.onsuccess = () => {
      const cursor = request.result;
      if (!cursor) return;
      if (!keys.has(String(cursor.key))) store.delete(cursor.key);
      cursor.continue();
    };
    return request;
  }).catch((error: unknown) => console.warn("Could not prune composer images", error));
}

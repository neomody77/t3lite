const SMALL_FILE_BYTES = 2 * 1024 * 1024;
const MAX_FAST_CONCURRENT = 2;
const DEFAULT_YIELD_EVERY_BYTES = 256 * 1024;

type NativeShellDownloadFn = (options: {
  readonly url: string;
  readonly filename?: string;
}) => Promise<unknown>;

function getNativeShellDownload(): NativeShellDownloadFn | undefined {
  if (typeof window === "undefined") return undefined;
  const candidate = (
    window as {
      __tshell?: { shell?: { download?: NativeShellDownloadFn } };
    }
  ).__tshell?.shell?.download;
  return typeof candidate === "function" ? candidate : undefined;
}

export async function tryNativeShellDownload(url: string, filename?: string): Promise<boolean> {
  const download = getNativeShellDownload();
  if (!download) return false;
  let resolved: URL;
  try {
    resolved = new URL(url, window.location.href);
  } catch {
    return false;
  }
  if (resolved.protocol !== "http:" && resolved.protocol !== "https:") {
    return false;
  }
  await download(filename ? { url: resolved.href, filename } : { url: resolved.href });
  return true;
}

class DownloadPriorityQueue {
  private fastActive = 0;
  private bulkActive = false;
  private readonly fastWaiters: Array<() => void> = [];
  private readonly bulkWaiters: Array<() => void> = [];

  async run<T>(isFast: boolean, task: () => Promise<T>): Promise<T> {
    await this.acquire(isFast);
    try {
      return await task();
    } finally {
      this.release(isFast);
    }
  }

  private acquire(isFast: boolean): Promise<void> {
    if (isFast) {
      if (this.fastActive < MAX_FAST_CONCURRENT) {
        this.fastActive += 1;
        return Promise.resolve();
      }
      return new Promise<void>((resolve) => {
        this.fastWaiters.push(() => {
          this.fastActive += 1;
          resolve();
        });
      });
    }
    if (!this.bulkActive) {
      this.bulkActive = true;
      return Promise.resolve();
    }
    return new Promise<void>((resolve) => {
      this.bulkWaiters.push(() => {
        this.bulkActive = true;
        resolve();
      });
    });
  }

  private release(isFast: boolean): void {
    if (isFast) {
      this.fastActive = Math.max(0, this.fastActive - 1);
      const next = this.fastWaiters.shift();
      if (next) next();
      return;
    }
    this.bulkActive = false;
    const next = this.bulkWaiters.shift();
    if (next) next();
  }
}

export const defaultDownloadQueue = new DownloadPriorityQueue();

function parseContentLength(response: Response): number | null {
  const raw = response.headers.get("Content-Length");
  if (!raw) return null;
  const parsed = Number.parseInt(raw, 10);
  return Number.isFinite(parsed) && parsed >= 0 ? parsed : null;
}

export async function fetchBlobChunked(
  response: Response,
  yieldEveryBytes = DEFAULT_YIELD_EVERY_BYTES,
): Promise<Blob> {
  const reader = response.body?.getReader?.();
  if (!reader) return response.blob();
  const mimeType = response.headers.get("Content-Type") || undefined;
  const chunks: Uint8Array<ArrayBuffer>[] = [];
  let bytesSinceYield = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      if (value && value.byteLength > 0) {
        // Copy into a standalone ArrayBuffer so BlobParts satisfies strict DOM typings.
        const copy = new Uint8Array(value.byteLength);
        copy.set(value);
        chunks.push(copy);
        bytesSinceYield += copy.byteLength;
        if (bytesSinceYield >= yieldEveryBytes) {
          bytesSinceYield = 0;
          await new Promise<void>((resolve) => setTimeout(resolve, 0));
        }
      }
    }
  } finally {
    reader.releaseLock();
  }
  return new Blob(chunks, mimeType ? { type: mimeType } : undefined);
}

export async function readQueuedResponseBlob(
  response: Response,
  queue: DownloadPriorityQueue = defaultDownloadQueue,
): Promise<Blob> {
  const contentLength = parseContentLength(response);
  const isFast = contentLength !== null && contentLength <= SMALL_FILE_BYTES;
  return queue.run(isFast, () => fetchBlobChunked(response));
}

export function triggerBlobAnchorDownload(blob: Blob, filename: string): void {
  const downloadUrl = URL.createObjectURL(blob);
  setTimeout(() => URL.revokeObjectURL(downloadUrl), 30_000);
  const anchor = document.createElement("a");
  anchor.href = downloadUrl;
  anchor.download = filename;
  anchor.click();
}

export async function downloadBlobResponseQueued(
  url: string,
  filename: string,
  fetchFallback?: (url: string) => Promise<Blob>,
): Promise<void> {
  if (await tryNativeShellDownload(url, filename)) {
    return;
  }
  const response = await fetch(url).catch(() => null);
  let blob: Blob;
  if (response?.ok) {
    blob = await readQueuedResponseBlob(response);
  } else if (fetchFallback) {
    blob = await fetchFallback(url);
  } else if (response) {
    throw new Error(`The file could not be loaded (HTTP ${response.status}).`);
  } else {
    throw new Error("The file could not be loaded. Try again.");
  }
  triggerBlobAnchorDownload(blob, filename);
}

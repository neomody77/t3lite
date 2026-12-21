import {
  createDataChannel,
  type ChannelRequest,
} from "@t3tools/client-runtime/connection/dataChannel";
import { msg } from "gt-react";
import { m } from "../i18n/messages";
import { logDataRequest } from "./transportDebug";

// XHR is the browser adapter for uploads with progress. Callers only need the status.
function postFile(input: ChannelRequest, route: "default" | "fallback"): Promise<Response> {
  return new Promise((resolve, reject) => {
    input.signal.throwIfAborted();
    const xhr = new XMLHttpRequest();
    const abort = () => xhr.abort();
    const cleanup = () => input.signal.removeEventListener("abort", abort);
    xhr.open("POST", input.path, true);
    xhr.timeout = 5 * 60_000;
    for (const [name, value] of Object.entries(input.headers)) xhr.setRequestHeader(name, value);
    xhr.upload.addEventListener("progress", (event) => {
      if (event.lengthComputable && event.total > 0) input.onProgress?.(event.loaded / event.total);
    });
    xhr.addEventListener("load", () => {
      if (xhr.status < 200 || xhr.status > 599) reject(new Error(m(msg("Upload failed"))));
      else resolve(new Response(null, { status: xhr.status }));
    });
    xhr.addEventListener("error", () => reject(new Error(m(msg("Upload failed")))));
    xhr.addEventListener("timeout", () => reject(new Error(m(msg("Upload timed out")))));
    xhr.addEventListener("abort", () => reject(new Error(m(msg("Upload cancelled")))));
    xhr.addEventListener("loadend", cleanup, { once: true });
    input.signal.addEventListener("abort", abort, { once: true });
    try {
      logDataRequest("dispatch", input, route);
      xhr.send(input.body);
    } catch (error) {
      cleanup();
      reject(error);
    }
  });
}

export function httpRequest(
  input: ChannelRequest,
  route: "default" | "fallback" = "default",
): Promise<Response> {
  if (input.method === "POST") return postFile(input, route);
  logDataRequest("dispatch", input, route);
  return fetch(input.path, {
    signal: input.signal,
    headers: input.headers,
    redirect: "error",
    cache: "no-store",
  });
}

export const dataChannel = createDataChannel({
  request(input) {
    logDataRequest("selection", input, "default");
    return httpRequest(input);
  },
});

export async function uploadFile(input: {
  environmentId: string;
  url: string;
  file: File;
  mimeType: string;
  signal: AbortSignal;
  onProgress: (fraction: number) => void;
  onDispatch: () => void;
}) {
  const origin = globalThis.location?.origin;
  const url = origin ? new URL(input.url, origin) : undefined;
  const path =
    url && url.origin === origin && !url.pathname.startsWith("//")
      ? url.pathname + url.search
      : input.url;
  const { response } = await dataChannel.request(
    input.environmentId,
    {
      method: "POST",
      path,
      headers: { "content-type": input.mimeType },
      body: input.file,
      signal: input.signal,
      onProgress: input.onProgress,
    },
    input.onDispatch,
  );
  await response.body?.cancel();
  if (!response.ok)
    throw new Error(m(msg("Upload rejected ({status})", { status: response.status })));
  input.onProgress(1);
}

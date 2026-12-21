import {
  primaryReadEnvironment,
  type EnvironmentRequestInit,
} from "@t3tools/client-runtime/connection/dataChannel";
import { dataChannel } from "./dataChannel";
import { httpTransport, logTransport, transportDebugEnabled } from "./transportDebug";

const snapshotPath =
  /^\/api\/orchestration\/(?:shell|threads\/[a-zA-Z0-9_-]+(?:\/(?:bounded|history|transcript))?)(?:\?[^#]*)?$/;

export function isSnapshotPath(path: string) {
  return path.length <= 4096 && snapshotPath.test(path);
}

export function fetchEnvironment(
  input: RequestInfo | URL,
  init?: EnvironmentRequestInit,
): Promise<Response> {
  const environmentId = init?.[primaryReadEnvironment];
  const fallback = (route: "default" | "fallback" = "default") => {
    if (transportDebugEnabled()) {
      try {
        const path =
          typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        const url = new URL(path, globalThis.location?.origin);
        const transport = httpTransport(url);
        if (transport && isSnapshotPath(url.pathname + url.search)) {
          logTransport("selection", "snapshot", transport, route);
          logTransport("dispatch", "snapshot", transport, route);
        }
      } catch {
        // Preserve native fetch behavior for unsupported URLs.
      }
    }
    return globalThis.fetch(input, init);
  };
  if (
    !environmentId ||
    init?.method !== "GET" ||
    init.credentials !== "include" ||
    init.body ||
    typeof location === "undefined" ||
    !(typeof input === "string" || input instanceof URL)
  )
    return fallback();
  const url = new URL(input, location.origin);
  const path = url.pathname + url.search;
  if (
    url.origin !== location.origin ||
    url.href !== location.origin + path ||
    !isSnapshotPath(path)
  )
    return fallback();
  const headers = new Headers(init.headers);
  if (headers.get("x-t3-orchestration-protocol") !== "2") return fallback();
  for (const key of headers.keys()) {
    if (!["accept", "x-t3-orchestration-protocol", "traceparent", "tracestate"].includes(key))
      return fallback();
  }
  return (
    dataChannel.tryRead(environmentId, {
      method: "GET",
      path,
      headers: { "x-t3-orchestration-protocol": "2" },
      signal: init.signal ?? new AbortController().signal,
    }) ?? fallback("fallback")
  );
}

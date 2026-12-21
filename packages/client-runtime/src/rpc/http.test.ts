import * as Effect from "effect/Effect";
import { HttpClient } from "effect/http";
import { describe, expect, it } from "vitest";

import { layerRemoteHttpClient } from "./http.ts";

describe("layerRemoteHttpClient", () => {
  it("omits b3 and traceparent headers during active spans for CORS compatibility", async () => {
    const capturedHeaders: Array<Headers> = [];
    const fakeFetch: typeof globalThis.fetch = async (_input, init) => {
      capturedHeaders.push(new Headers(init?.headers));
      return new Response("{}", {
        status: 200,
        headers: { "content-type": "application/json" },
      });
    };

    await Effect.gen(function* () {
      const client = yield* HttpClient.HttpClient;
      yield* client.get("http://127.0.0.1:50717/.well-known/t3/environment");
    }).pipe(
      Effect.withSpan("test.remoteFetch"),
      Effect.provide(layerRemoteHttpClient(fakeFetch)),
      Effect.runPromise,
    );

    expect(capturedHeaders).toHaveLength(1);
    const headers = capturedHeaders[0]!;
    expect(headers.get("b3")).toBeNull();
    expect(headers.get("traceparent")).toBeNull();
    expect(headers.get("tracestate")).toBeNull();
  });
});

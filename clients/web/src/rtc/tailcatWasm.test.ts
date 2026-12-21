import { afterEach, expect, it, vi } from "vite-plus/test";

function fixture() {
  vi.stubGlobal("location", new URL("https://app.test/"));
  vi.stubGlobal("navigator", { onLine: true });
  vi.stubGlobal("document", {
    createElement: () => ({ remove() {} }),
    head: { append: (script: HTMLScriptElement) => script.onload?.(new Event("load")) },
  });
  const dial = vi.fn();
  const run = vi.fn(() => {
    vi.stubGlobal("tailcatDial", dial);
    return new Promise<void>(() => {});
  });
  vi.stubGlobal(
    "Go",
    class {
      importObject = {};
      run = run;
    },
  );
  const fetch = vi.fn<typeof globalThis.fetch>();
  vi.stubGlobal("fetch", fetch);
  return { fetch, run, dial };
}

function wasm() {
  return new Response(Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0), {
    headers: { "content-type": "application/wasm" },
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.resetModules();
});

it.each(["hit", "changed", "miss", "corrupt"])(
  "revalidates the cached module on %s",
  async (kind) => {
    const { loadTailcat, prepareCachedTailcat } = await import("./tailcatWasm");
    const { fetch, run, dial } = fixture();
    const cached = kind === "corrupt" ? new Response("invalid") : wasm();
    cached.headers.set("etag", '"old"');
    const current = wasm();
    current.headers.set("etag", kind === "changed" ? '"new"' : '"old"');
    if (kind === "miss") fetch.mockRejectedValueOnce(new TypeError("cache disabled"));
    else fetch.mockResolvedValueOnce(cached);
    fetch.mockResolvedValueOnce(current);
    const streaming = vi.spyOn(WebAssembly, "instantiateStreaming");
    try {
      prepareCachedTailcat();
      await Promise.resolve();
      expect(fetch).toHaveBeenCalledExactlyOnceWith("/rtc/tailcat.wasm", {
        mode: "same-origin",
        redirect: "error",
        cache: "only-if-cached",
      });
      expect(run).not.toHaveBeenCalled();
      expect(await loadTailcat()).toBe(dial);
      expect(fetch).toHaveBeenCalledTimes(2);
      expect(streaming).toHaveBeenCalledTimes(kind === "hit" ? 0 : 1);
      expect(run).toHaveBeenCalledOnce();
    } finally {
      streaming.mockRestore();
    }
  },
);

it("recovers a reset after headers with one shared retry and one runtime", async () => {
  const { loadTailcat } = await import("./tailcatWasm");
  const { fetch, run, dial } = fixture();
  const broken = new ReadableStream({
    start(controller) {
      controller.error(new TypeError("network reset"));
    },
  });
  fetch
    .mockResolvedValueOnce(
      new Response(broken, { headers: { "content-type": "application/wasm" } }),
    )
    .mockResolvedValueOnce(wasm());
  expect(await Promise.all([loadTailcat(), loadTailcat()])).toEqual([dial, dial]);
  expect(fetch).toHaveBeenCalledTimes(2);
  expect(fetch).toHaveBeenLastCalledWith("/rtc/tailcat.wasm", {
    mode: "same-origin",
    redirect: "error",
    cache: "reload",
  });
  expect(run).toHaveBeenCalledOnce();
});

it.each(["offline", "http", "invalid", "reset"])("bounds static retry for %s", async (kind) => {
  const { loadTailcat } = await import("./tailcatWasm");
  const { fetch, run } = fixture();
  if (kind === "offline") vi.stubGlobal("navigator", { onLine: false });
  if (kind === "http") fetch.mockResolvedValue(new Response(null, { status: 404 }));
  else if (kind === "invalid") fetch.mockResolvedValue(new Response("not wasm"));
  else fetch.mockRejectedValue(new TypeError("network reset"));
  await expect(loadTailcat()).rejects.toThrow("Tailcat unavailable");
  expect(fetch).toHaveBeenCalledTimes(kind === "reset" ? 2 : 1);
  expect(run).not.toHaveBeenCalled();
});

import { expect, it, vi } from "vite-plus/test";
import { resumableBody } from "./resumeRead";

function broken(part = false) {
  let first = true;
  return new Response(
    new ReadableStream<Uint8Array>(
      {
        pull(c) {
          if (!first) return c.error(new Error("lost connection"));
          first = false;
          c.enqueue(Uint8Array.of(1, 2));
        },
      },
      { highWaterMark: 0 },
    ),
    {
      status: part ? 206 : 200,
      headers: {
        "x-t3lite-revision": "v1",
        "content-length": "4",
        ...(part ? { "content-range": "bytes 3-6/10" } : {}),
      },
    },
  );
}
function remaining(range: string, revision = "v1") {
  return new Response(Uint8Array.of(3, 4), {
    status: 206,
    headers: { "content-length": "2", "content-range": range, "x-t3lite-revision": revision },
  });
}

it.each([false, true])("resumes only the missing suffix (partial=%s)", async (part) => {
  const resume = vi.fn(async () => remaining(part ? "bytes 5-6/10" : "bytes 2-3/4"));
  const body = resumableBody(broken(part), new AbortController().signal, resume);
  expect(new Uint8Array(await new Response(body).arrayBuffer())).toEqual(Uint8Array.of(1, 2, 3, 4));
  expect(resume).toHaveBeenCalledExactlyOnceWith(
    part ? "bytes=5-6" : "bytes=2-3",
    expect.any(AbortSignal),
  );
});

it.each(["changed", "wrong-offset", "full", "short"])("rejects unsafe suffix: %s", async (mode) => {
  const resume = vi.fn(async () => {
    if (mode === "full") return new Response("abcd");
    if (mode === "short")
      return new Response("a", {
        status: 206,
        headers: {
          "content-length": "2",
          "content-range": "bytes 2-3/4",
          "x-t3lite-revision": "v1",
        },
      });
    return remaining(
      mode === "changed" ? "bytes 2-3/4" : "bytes 1-2/4",
      mode === "changed" ? "v2" : "v1",
    );
  });
  const body = resumableBody(broken(), new AbortController().signal, resume);
  await expect(new Response(body).arrayBuffer()).rejects.toThrow();
  expect(resume).toHaveBeenCalledTimes(1);
});

it("never retries cancelled reads or files without a revision", async () => {
  const resume = vi.fn();
  const controller = new AbortController();
  const reader = resumableBody(broken(), controller.signal, resume)!.getReader();
  await reader.read();
  controller.abort();
  await expect(reader.read()).rejects.toMatchObject({ name: "AbortError" });
  const mutable = broken();
  mutable.headers.delete("x-t3lite-revision");
  await expect(
    new Response(resumableBody(mutable, new AbortController().signal, resume)).arrayBuffer(),
  ).rejects.toThrow("lost connection");
  expect(resume).not.toHaveBeenCalled();
});

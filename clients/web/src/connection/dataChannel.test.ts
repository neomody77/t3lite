import { createDataChannel } from "@t3tools/client-runtime/connection/dataChannel";
import { expect, it, vi } from "vite-plus/test";

function fixture() {
  const request = () => vi.fn(async () => new Response(null, { status: 204 }));
  const base = { request: request() };
  const fallback = { request: request() };
  const preferred = {
    request: request(),
    isReady: vi.fn(() => false),
    waitReady: vi.fn(async () => false),
  };
  const owner = new AbortController();
  const caller = new AbortController();
  const channel = createDataChannel(base);
  const input = { method: "POST" as const, path: "/allowed", signal: caller.signal, headers: {} };
  const dispatch = vi.fn();
  channel.attach("one", {
    lifetime: owner.signal,
    preferred,
    fallback,
    accepts: (req) => req.path === input.path,
    waitMs: () => 100,
  });
  return { channel, owner, caller, preferred, fallback, base, input, dispatch };
}

it("never shares a lease across environments or unapproved paths", async () => {
  const { channel, input, preferred, base, fallback } = fixture();
  preferred.isReady.mockReturnValue(true);
  await channel.request("two", input);
  await channel.request("one", { ...input, path: "/other" });
  expect(base.request).toHaveBeenCalledTimes(2);
  expect(preferred.request).not.toHaveBeenCalled();
  expect(fallback.request).not.toHaveBeenCalled();
});

it.each(["owner", "caller"] as const)(
  "does not send after %s cancellation during selection",
  async (key) => {
    const f = fixture();
    const pending = f.channel.request("one", f.input, f.dispatch);
    f[key].abort();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(f.dispatch).not.toHaveBeenCalled();
    expect(f.fallback.request).not.toHaveBeenCalled();
    expect(f.base.request).not.toHaveBeenCalled();
  },
);

it("does not replay a failed write when the preferred path becomes available", async () => {
  const { channel, input, preferred, fallback, dispatch } = fixture();
  fallback.request.mockImplementationOnce(async () => {
    preferred.isReady.mockReturnValue(true);
    throw new Error("lost acknowledgement");
  });
  await expect(channel.request("one", input, dispatch)).rejects.toThrow("lost acknowledgement");
  expect(dispatch).toHaveBeenCalledTimes(1);
  expect(preferred.request).not.toHaveBeenCalled();
  await channel.request("one", input);
  expect(preferred.request).toHaveBeenCalledTimes(1);
  expect(fallback.request).toHaveBeenCalledTimes(1);
});

// Only handle this app's signed same-origin media reads. Never intercept HTML,
// scripts, writes, auth, cross-origin requests, or the explicitly selected relay.
self.addEventListener("activate", (event) => event.waitUntil(self.clients.claim()));
// A navigation can commit after the activation-time claim has already run.
self.addEventListener("message", (event) => {
  if (
    event.data === "t3lite:claim-reader:v1" &&
    event.origin === self.location.origin &&
    event.source?.type === "window" &&
    event.source.frameType === "top-level"
  ) {
    event.waitUntil(self.clients.claim());
  }
});
self.addEventListener("fetch", (event) => {
  const r = event.request;
  if (
    r.method !== "GET" ||
    !event.clientId ||
    !["image", "audio", "video", ""].includes(r.destination) ||
    r.headers.has("X-T3lite-Relay")
  )
    return;
  const url = new URL(r.url);
  if (
    url.origin !== self.location.origin ||
    url.search ||
    !/^\/api\/assets\/[^/]+\/[^/]+$/.test(url.pathname)
  )
    return;
  event.respondWith(read(event.clientId, r, url.pathname));
});
async function read(id, request, path, attempt = 0) {
  const client = await self.clients.get(id);
  if (!client || client.type !== "window") return fetch(request);
  const { port1: port, port2 } = new MessageChannel();
  return new Promise((resolve) => {
    let controller,
      pending,
      closed = false;
    // A refresh can render media before the session mounts. Retry the claim,
    // never the GET: only the port that receives 'start' may transfer bytes.
    let timer = setTimeout(
      () => {
        if (attempt >= 4) return relay();
        close();
        resolve(read(id, request, path, attempt + 1));
      },
      150 * 2 ** attempt,
    );
    function close() {
      closed = true;
      clearTimeout(timer);
      request.signal.removeEventListener("abort", cancel);
      port.close();
      pending?.();
    }
    function relay() {
      close();
      resolve(fetch(request));
    }
    function cancel() {
      if (closed) return;
      port.postMessage("cancel");
      close();
      if (controller) controller.error(new Error("Asset transfer interrupted"));
      else resolve(Response.error());
    }
    if (request.signal.aborted) return cancel();
    request.signal.addEventListener("abort", cancel, { once: true });
    port.onmessage = ({ data }) => {
      if (closed) return;
      clearTimeout(timer);
      if (data.type === "claim") {
        timer = setTimeout(cancel, 35000);
        port.postMessage("start");
      } else if (data.type === "relay" && !controller) relay();
      else if (data.type === "response" && !controller) {
        const body = new ReadableStream({
          start(c) {
            controller = c;
          },
          pull() {
            if (closed) return;
            timer = setTimeout(cancel, 90000);
            return new Promise((done) => {
              pending = done;
              port.postMessage("pull");
            });
          },
          cancel() {
            if (!closed) {
              port.postMessage("cancel");
              close();
            }
          },
        });
        try {
          resolve(new Response(body, { status: data.status, headers: data.headers }));
        } catch {
          cancel();
          resolve(Response.error());
        }
      } else if (data.type === "chunk" && controller && pending) {
        const done = pending;
        pending = undefined;
        controller.enqueue(data.bytes);
        done();
      } else if (data.type === "end" && controller) {
        controller.close();
        close();
      } else cancel();
    };
    client.postMessage({ type: "t3lite:asset:v1", path, range: request.headers.get("range") }, [
      port2,
    ]);
  });
}

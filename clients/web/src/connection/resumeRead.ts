type Resume = (range: string, signal: AbortSignal) => Promise<Response>;

// Only direct, immutable attachment responses carry this internal revision. Keep the
// original consumer's response and backpressure; never replay a write or restart at zero.
export function resumableBody(response: Response, signal: AbortSignal, resume: Resume) {
  const revision = response.headers.get("x-t3lite-revision");
  const length = Number(response.headers.get("content-length"));
  const range = /^bytes (\d+)-(\d+)\/(\d+)$/.exec(response.headers.get("content-range") ?? "");
  if (
    !response.body ||
    !revision ||
    !Number.isSafeInteger(length) ||
    length < 1 ||
    (response.status !== 200 && response.status !== 206) ||
    (response.status === 206) !== !!range
  )
    return response.body;
  const start = range ? Number(range[1]) : 0;
  const end = range ? Number(range[2]) : length - 1;
  const total = range ? Number(range[3]) : length;
  if (
    ![start, end, total].every(Number.isSafeInteger) ||
    end >= total ||
    end - start + 1 !== length
  )
    return response.body;
  const cancelled = new AbortController();
  const active = AbortSignal.any([signal, cancelled.signal]);
  let reader = response.body.getReader();
  let offset = start;
  let retried = false;
  return new ReadableStream<Uint8Array>(
    {
      async pull(controller) {
        try {
          let chunk: ReadableStreamReadResult<Uint8Array>;
          try {
            chunk = await reader.read();
          } catch (error) {
            active.throwIfAborted();
            if (retried || offset === start || offset > end) throw error;
            retried = true;
            const next = await resume(`bytes=${offset}-${end}`, active);
            if (
              active.aborted ||
              !next.body ||
              next.status !== 206 ||
              next.headers.get("x-t3lite-revision") !== revision ||
              next.headers.get("content-range") !== `bytes ${offset}-${end}/${total}` ||
              next.headers.get("content-length") !== String(end - offset + 1)
            ) {
              await next.body?.cancel().catch(() => {});
              throw new Error("Attachment changed or range unavailable", { cause: error });
            }
            reader = next.body.getReader();
            chunk = await reader.read();
          }
          active.throwIfAborted();
          if (chunk.done) {
            if (offset !== end + 1) throw new Error("Incomplete attachment");
            controller.close();
            return;
          }
          offset += chunk.value.byteLength;
          if (offset > end + 1) throw new Error("Unexpected attachment length");
          controller.enqueue(chunk.value);
        } catch (error) {
          controller.error(error);
          await reader.cancel().catch(() => {});
        }
      },
      cancel(reason) {
        cancelled.abort();
        return reader.cancel(reason).catch(() => {});
      },
    },
    { highWaterMark: 0 },
  );
}

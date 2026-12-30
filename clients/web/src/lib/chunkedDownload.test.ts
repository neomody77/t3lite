import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import {
  downloadBlobResponseQueued,
  fetchBlobChunked,
  tryNativeShellDownload,
} from "./chunkedDownload";

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("chunkedDownload", () => {
  it("delegates http/https URLs to window.__tshell.shell.download when available", async () => {
    const nativeDownload = vi.fn().mockResolvedValue({ path: "/Users/me/Downloads/demo.mp4" });
    vi.stubGlobal("window", {
      location: { href: "http://t3lite.tshell.localhost/" },
      __tshell: { shell: { download: nativeDownload } },
    });
    const fetchSpy = vi.spyOn(globalThis, "fetch");

    const handled = await tryNativeShellDownload("/api/assets/tok/demo.mp4", "demo.mp4");

    expect(handled).toBe(true);
    expect(nativeDownload).toHaveBeenCalledWith({
      url: "http://t3lite.tshell.localhost/api/assets/tok/demo.mp4",
      filename: "demo.mp4",
    });
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("ignores non-http(s) URLs for native download", async () => {
    const nativeDownload = vi.fn();
    vi.stubGlobal("window", {
      location: { href: "http://t3lite.tshell.localhost/" },
      __tshell: { shell: { download: nativeDownload } },
    });

    expect(await tryNativeShellDownload("data:text/plain,hi", "hi.txt")).toBe(false);
    expect(nativeDownload).not.toHaveBeenCalled();
  });

  it("reads streamed response chunks into a Blob with periodic macrotask yields", async () => {
    const chunkA = new Uint8Array(200 * 1024).fill(1);
    const chunkB = new Uint8Array(150 * 1024).fill(2);
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(chunkA);
        controller.enqueue(chunkB);
        controller.close();
      },
    });
    const response = new Response(stream, { headers: { "Content-Type": "video/mp4" } });

    const blob = await fetchBlobChunked(response, 128 * 1024);

    expect(blob.size).toBe(chunkA.byteLength + chunkB.byteLength);
    expect(blob.type).toBe("video/mp4");
  });

  it("uses native download instead of fetch in downloadBlobResponseQueued", async () => {
    const nativeDownload = vi.fn().mockResolvedValue({ path: "/tmp/a.mp4" });
    vi.stubGlobal("window", {
      location: { href: "http://t3lite.tshell.localhost/" },
      __tshell: { shell: { download: nativeDownload } },
    });
    using fetchSpy = vi.spyOn(globalThis, "fetch");

    await downloadBlobResponseQueued("https://app.example.test/a.mp4", "a.mp4");

    expect(nativeDownload).toHaveBeenCalledWith({
      url: "https://app.example.test/a.mp4",
      filename: "a.mp4",
    });
    expect(fetchSpy).not.toHaveBeenCalled();
  });
});

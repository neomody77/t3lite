import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { isForegroundHandoffActive } from "./foreground-handoff";
import { downloadWorkspaceFile } from "./workspaceFileDownload";

const native = vi.hoisted(() => ({
  platform: { OS: "android" },
  download: vi.fn(),
  pick: vi.fn(),
  copy: vi.fn(),
  remove: vi.fn(),
  share: vi.fn(),
}));

vi.mock("react-native", () => ({ Platform: native.platform }));
vi.mock("./uuid", () => ({ uuidv4: () => "test" }));
vi.mock("expo-sharing", () => ({ isAvailableAsync: async () => true, shareAsync: native.share }));
vi.mock("expo-file-system", () => {
  class Directory {
    static pickDirectoryAsync = native.pick;
    readonly exists = true;
    readonly uri: string;
    constructor(parent: Directory | string, name: string) {
      this.uri = `${typeof parent === "string" ? parent : parent.uri}/${name}`;
    }
    create() {}
    list() {
      return [];
    }
    delete() {
      native.remove(this.uri);
    }
  }
  class File {
    static downloadFileAsync = native.download;
    readonly uri: string;
    constructor(parent: Directory | string, name?: string) {
      this.uri = typeof parent === "string" ? parent : `${parent.uri}/${name}`;
    }
    copy(...args: unknown[]) {
      return native.copy(this.uri, ...args);
    }
  }
  return { Directory, File, Paths: { cache: "file:///cache" } };
});

const url = "http://127.0.0.1:4123/route/assets/file?signature=secret%2Bvalue";
const destination = { uri: "content://provider/tree/downloads" };
const input = { url, name: "folder\\../x?#%.bin", signal: new AbortController().signal };

describe("downloadWorkspaceFile", () => {
  beforeEach(() => {
    vi.resetAllMocks();
    native.platform.OS = "android";
    native.pick.mockResolvedValue(destination);
  });

  it("passes the routed URL intact to native download and holds the lease through SAF copy", async () => {
    native.pick.mockImplementationOnce(async () => {
      expect(isForegroundHandoffActive()).toBe(true);
      return destination;
    });
    const write = Promise.withResolvers<void>();
    const started = Promise.withResolvers<void>();
    native.copy.mockImplementationOnce(() => {
      started.resolve();
      return write.promise;
    });
    const result = downloadWorkspaceFile(input);
    await started.promise;
    const file = native.download.mock.calls[0]![1];
    expect(native.download).toHaveBeenCalledWith(url, file, { signal: input.signal });
    expect(file.uri).toMatch(/\/x___\.bin$/);
    expect(native.copy).toHaveBeenCalledWith(file.uri, destination, { overwrite: false });
    expect(native.remove).not.toHaveBeenCalled();
    write.resolve();
    await expect(result).resolves.toBe("saved");
    expect(native.remove).toHaveBeenCalledOnce();
    expect(native.share).not.toHaveBeenCalled();
  });

  it("treats native picker dismissal as cancellation and releases the handoff", async () => {
    native.pick.mockRejectedValueOnce(Object.assign(new Error(), { code: "ERR_PICKER_CANCELLED" }));
    await expect(downloadWorkspaceFile(input)).resolves.toBe("cancelled");
    expect(isForegroundHandoffActive()).toBe(false);
    expect(native.copy).not.toHaveBeenCalled();
    expect(native.remove).toHaveBeenCalledOnce();
  });

  it("does not write when aborted while picking a folder", async () => {
    const controller = new AbortController();
    native.pick.mockImplementationOnce(async () => {
      controller.abort();
      return destination;
    });
    await expect(downloadWorkspaceFile({ ...input, signal: controller.signal })).resolves.toBe(
      "cancelled",
    );
    expect(native.copy).not.toHaveBeenCalled();
    expect(native.remove).toHaveBeenCalledOnce();
  });

  it("cleans a partial transfer on abort without opening a picker", async () => {
    const controller = new AbortController();
    native.download.mockImplementationOnce(async () => {
      controller.abort();
      throw new Error(url);
    });
    await expect(downloadWorkspaceFile({ ...input, signal: controller.signal })).resolves.toBe(
      "cancelled",
    );
    expect(native.pick).not.toHaveBeenCalled();
    expect(native.remove).toHaveBeenCalledOnce();
  });

  it.each(["download", "pick", "copy"] as const)(
    "cleans up and redacts %s failures",
    async (step) => {
      native[step].mockRejectedValueOnce(new Error(url));
      await expect(downloadWorkspaceFile(input)).rejects.toThrow("Could not save file");
      expect(native.remove).toHaveBeenCalledOnce();
      expect(isForegroundHandoffActive()).toBe(false);
    },
  );

  it("offers Save to Files on iOS without claiming a confirmed save", async () => {
    native.platform.OS = "ios";
    await expect(downloadWorkspaceFile({ ...input, name: "../.." })).resolves.toBe("shared");
    expect(native.share).toHaveBeenCalledWith(
      expect.stringMatching(/\/download$/),
      expect.objectContaining({ mimeType: "application/octet-stream" }),
    );
    expect(native.pick).not.toHaveBeenCalled();
    expect(isForegroundHandoffActive()).toBe(false);
  });
});

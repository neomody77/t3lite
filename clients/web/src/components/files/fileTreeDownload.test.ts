import { describe, expect, it } from "vite-plus/test";

import { fileTreeDownloadResource } from "./fileTreeDownload";

describe("fileTreeDownloadResource", () => {
  const entry = {
    workspaceRoot: "C:\\remote workspace",
    filePath: "build/预算 #1% + final.zip",
    isDirectory: false,
    canReadFiles: true,
  };

  it("requests an attachment under the host root without URL-encoding the binary filename", () => {
    expect(fileTreeDownloadResource(entry)).toEqual({
      _tag: "draft-workspace-file",
      cwd: entry.workspaceRoot,
      path: "./build/预算 #1% + final.zip",
      disposition: "attachment",
    });
  });

  it("keeps a literal tilde directory relative to the selected workspace", () => {
    expect(
      fileTreeDownloadResource({ ...entry, workspaceRoot: "/repo", filePath: "~/notes" }),
    ).toMatchObject({ cwd: "/repo", path: "./~/notes" });
  });

  it("excludes directories and sessions without filesystem read access", () => {
    expect(fileTreeDownloadResource({ ...entry, isDirectory: true })).toBeNull();
    expect(fileTreeDownloadResource({ ...entry, canReadFiles: false })).toBeNull();
  });
});

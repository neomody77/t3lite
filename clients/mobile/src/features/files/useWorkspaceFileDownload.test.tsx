import { EnvironmentId, ThreadId } from "@t3tools/contracts";
import { act, createRef, useImperativeHandle } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vite-plus/test";
import { useWorkspaceFileDownload } from "./useWorkspaceFileDownload";

const mocks = vi.hoisted(() => ({
  refreshAssetUrl: vi.fn(),
  downloadWorkspaceFile: vi.fn(),
  alert: vi.fn(),
  error: vi.fn(),
}));
vi.mock("../../state/assets", () => ({ refreshAssetUrl: mocks.refreshAssetUrl }));
vi.mock("../../lib/workspaceFileDownload", () => ({
  downloadWorkspaceFile: mocks.downloadWorkspaceFile,
}));
vi.mock("../../components/ui/Dialog", () => ({ alert: mocks.alert, error: mocks.error }));
vi.mock("gt-react-native", () => ({ useGT: () => (value: string) => value }));

it("signs the complete file on demand, prevents duplicate downloads and drops stale workspace actions", async () => {
  const environmentId = EnvironmentId.make("fixture");
  const threadId = ThreadId.make("thread");
  const root = createRoot(document.createElement("div"));
  const action = createRef<Pick<ReturnType<typeof useWorkspaceFileDownload>, "download">>();
  function Harness(props: { readonly draft: boolean; readonly allowed: boolean }) {
    const { download } = useWorkspaceFileDownload({
      environmentId,
      threadId: props.draft ? null : threadId,
      cwd: "/repo",
      canReadFiles: props.allowed,
    });
    useImperativeHandle(action, () => ({ download }), [download]);
    return null;
  }
  try {
    await act(() => root.render(<Harness draft={false} allowed />));
    const first = action.current!.download!;
    expect(mocks.refreshAssetUrl).not.toHaveBeenCalled();
    mocks.refreshAssetUrl.mockResolvedValue("https://example.invalid/signed");
    mocks.downloadWorkspaceFile.mockResolvedValue("saved");
    await act(async () => {
      await Promise.all([first("dir/report.bin"), first("dir/report.bin")]);
    });
    expect(mocks.refreshAssetUrl).toHaveBeenCalledExactlyOnceWith(
      environmentId,
      { _tag: "media-file", threadId, path: "/repo/dir/report.bin", disposition: "attachment" },
      expect.any(AbortSignal),
    );
    expect(mocks.downloadWorkspaceFile).toHaveBeenCalledExactlyOnceWith({
      url: "https://example.invalid/signed",
      name: "report.bin",
      signal: expect.any(AbortSignal),
    });
    expect(mocks.alert).toHaveBeenCalledOnce();
    await act(() => root.render(<Harness draft allowed />));
    await first("old.bin");
    expect(mocks.refreshAssetUrl).toHaveBeenCalledOnce();
    mocks.downloadWorkspaceFile.mockResolvedValue("cancelled");
    await act(async () => {
      await action.current!.download!("~/notes.txt");
    });
    expect(mocks.refreshAssetUrl).toHaveBeenLastCalledWith(
      environmentId,
      {
        _tag: "draft-workspace-file",
        cwd: "/repo",
        path: "./~/notes.txt",
        disposition: "attachment",
      },
      expect.any(AbortSignal),
    );
    expect(mocks.alert).toHaveBeenCalledOnce();
    expect(mocks.error).not.toHaveBeenCalled();
    await act(() => root.render(<Harness draft allowed={false} />));
    expect(action.current?.download).toBeUndefined();
  } finally {
    await act(() => root.unmount());
  }
});

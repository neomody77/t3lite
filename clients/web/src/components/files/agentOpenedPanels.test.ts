import { EnvironmentId, ThreadId } from "@t3tools/contracts";
import { beforeEach, describe, expect, it } from "vite-plus/test";

import { selectThreadRightPanelState, useRightPanelStore } from "~/rightPanelStore";
import {
  handlePanelStreamEvent,
  resetAgentOpenedPanelsForTests,
} from "./agentOpenedPanels";

const envId = EnvironmentId.make("env-panel-test");
const threadId = ThreadId.make("thread-panel-test");
const threadRef = { environmentId: envId, threadId };

beforeEach(() => {
  resetAgentOpenedPanelsForTests();
  useRightPanelStore.setState({
    byThreadKey: {},
    threadPanelVisibilityByThreadKey: {},
    userActionRevisionByThreadKey: {},
    closeRevisionByThreadKey: {},
  });
});

describe("handlePanelStreamEvent", () => {
  it("records ready sequence baseline without opening a surface", () => {
    handlePanelStreamEvent(envId, { type: "ready", sequence: 5 });
    handlePanelStreamEvent(envId, {
      type: "panel.open",
      sequence: 5,
      threadId,
      path: "/tmp/old",
      kind: "directory",
      createdAt: "2026-12-25T00:00:00Z",
    });
    expect(selectThreadRightPanelState(useRightPanelStore.getState().byThreadKey, threadRef)).toMatchObject({
      isOpen: false,
      surfaces: [],
    });
  });

  it("opens directories and files for newer sequences and deduplicates repeats", () => {
    handlePanelStreamEvent(envId, { type: "ready", sequence: 1 });
    handlePanelStreamEvent(envId, {
      type: "panel.open",
      sequence: 2,
      threadId,
      path: "/tmp/outputs/",
      kind: "directory",
      title: "Outputs",
      focus: true,
      createdAt: "2026-12-25T00:00:01Z",
    });
    const afterDir = selectThreadRightPanelState(
      useRightPanelStore.getState().byThreadKey,
      threadRef,
    );
    expect(afterDir.isOpen).toBe(true);
    expect(afterDir.activeSurfaceId).toBe("folder:/tmp/outputs");
    expect(afterDir.surfaces).toEqual([
      {
        id: "folder:/tmp/outputs",
        kind: "folder",
        rootPath: "/tmp/outputs",
        title: "Outputs",
        selectedFile: null,
        revealLine: null,
        revealRequestId: 0,
      },
    ]);

    // Duplicate sequence is ignored even if path differs.
    handlePanelStreamEvent(envId, {
      type: "panel.open",
      sequence: 2,
      threadId,
      path: "/tmp/ignored",
      kind: "directory",
      createdAt: "2026-12-25T00:00:02Z",
    });
    expect(
      selectThreadRightPanelState(useRightPanelStore.getState().byThreadKey, threadRef).surfaces,
    ).toHaveLength(1);

    handlePanelStreamEvent(envId, {
      type: "panel.open",
      sequence: 3,
      threadId,
      path: "/tmp/outputs/report.md",
      kind: "file",
      createdAt: "2026-12-25T00:00:03Z",
    });
    expect(
      selectThreadRightPanelState(useRightPanelStore.getState().byThreadKey, threadRef)
        .activeSurfaceId,
    ).toBe("file:/tmp/outputs/report.md");
  });
});

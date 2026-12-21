import { describe, expect, it } from "vite-plus/test";

import { buildThreadActionMenuItems, type ThreadActionMenuState } from "./threadActionMenu.logic";

const baseState: ThreadActionMenuState = {
  canOperate: true,
  branch: null,
  projectFilter: null,
  isPinned: false,
  isSettled: false,
  autoSettleEnabled: true,
  isSnoozed: false,
  canSnoozeNow: true,
  isRegeneratingTitle: false,
  isRunning: false,
  hasCompletedRun: true,
  supports: {
    settlement: true,
    autoSettleOptOut: true,
    snooze: true,
    pinning: true,
    titleRegeneration: true,
  },
  snoozePresets: [
    { id: "hour", label: "In 1 hour", whenLabel: "3:00 PM", snoozedUntil: "2026-08-07T15:00:00Z" },
  ],
};

describe("buildThreadActionMenuItems", () => {
  it.each([false, true])(
    "disables both lifecycle directions without permission (reversed: %s)",
    (reversed) => {
      const items = buildThreadActionMenuItems({
        ...baseState,
        canOperate: false,
        isPinned: reversed,
        isSettled: reversed,
        isSnoozed: reversed,
      });
      const expected = reversed
        ? [
            "unpin",
            "unsettle",
            "unsnooze",
            "rename",
            "regenerate-title",
            "auto-settle",
            "archive",
            "delete",
          ]
        : [
            "pin",
            "settle",
            "snooze",
            "rename",
            "regenerate-title",
            "auto-settle",
            "archive",
            "delete",
          ];
      expect(items.filter((item) => item.disabled).map((item) => item.id)).toEqual(expected);
      expect(items.find((item) => item.id === "labels")?.disabled).not.toBe(true);
    expect(items.find((item) => item.id === "export")?.disabled).not.toBe(true);
      expect(
        items.find((item) => item.id === "snooze")?.children?.every((child) => child.disabled) ??
          true,
      ).toBe(true);
    },
  );

  it("disables archive and turning into a project while the thread is running", () => {
    const items = buildThreadActionMenuItems({
      ...baseState,
      isRunning: true,
      canTurnIntoProject: true,
    });
    expect(items.find((item) => item.id === "archive")?.disabled).toBe(true);
    expect(items.find((item) => item.id === "turn-into-project")?.disabled).toBe(true);
  });

  it.each([
    ["while the thread is running", { isRunning: true }],
    ["before any run has completed", { hasCompletedRun: false }],
  ])("omits mark unread %s", (_, overrides) => {
    const items = buildThreadActionMenuItems({ ...baseState, ...overrides });
    expect(items.map((item) => item.id)).not.toContain("mark-unread");
  });

  it("disables only rename where no inline title editor exists", () => {
    const items = buildThreadActionMenuItems({ ...baseState, canRename: false });
    expect(items.filter((item) => item.disabled).map((item) => item.id)).toEqual(["rename"]);
  });

  it("unifies folder and plain labels under one Labels submenu mirroring Snooze", () => {
    const choices = [
      { tag: "Later", assigned: true, isFolder: true },
      { tag: "Review", assigned: false, isFolder: false },
    ];
    const items = buildThreadActionMenuItems({
      ...baseState,
      labelChoices: choices,
    });
    expect(items.map((item) => item.id)).not.toContain("folders");
    const labels = items.find((item) => item.id === "labels");
    expect(labels?.children).toEqual([
      { id: "label-toggle:Later", label: "Later", icon: "folder", checked: true },
      { id: "label-toggle:Review", label: "Review", icon: "hash", checked: false },
      { id: "labels:custom", label: "Custom…", separatorBefore: true },
    ]);

    const readOnly = buildThreadActionMenuItems({
      ...baseState,
      canOperate: false,
      labelChoices: choices,
    });
    const readOnlyLabels = readOnly.find((item) => item.id === "labels");
    expect(readOnlyLabels?.disabled).not.toBe(true);
    expect(
      readOnlyLabels?.children?.map((child) => [child.id, Boolean(child.disabled)]),
    ).toEqual([
      ["label-toggle:Later", true],
      ["label-toggle:Review", true],
      ["labels:custom", false],
    ]);
  });

  it("includes Export thread and keeps it enabled without operate permission", () => {
    const items = buildThreadActionMenuItems({ ...baseState, canOperate: false });
    const exportItem = items.find((item) => item.id === "export");
    expect(exportItem).toMatchObject({ id: "export", label: "Export thread", icon: "download" });
    expect(exportItem?.disabled).not.toBe(true);
  });
});

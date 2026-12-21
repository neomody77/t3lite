import type { EnvironmentId } from "@t3tools/contracts";
import { expect, it, vi } from "vite-plus/test";

import type { WorkspaceEnvironment } from "../../state/workspaceModel";
import { buildHomeListFilterMenuItems, homeListFilterEnvironments } from "./home-list-filter-menu";

function environment(
  environmentId: string,
  environmentLabel: string,
  isEnabled: boolean,
): WorkspaceEnvironment {
  return {
    environmentId: environmentId as EnvironmentId,
    environmentLabel,
    displayUrl: "",
    isRelayManaged: false,
    isEnabled,
    connectionState: isEnabled ? "connected" : "available",
    connectionError: null,
    connectionErrorTraceId: null,
  };
}

it("offers only switched-on environments, sorted by label", () => {
  expect(
    homeListFilterEnvironments([
      environment("env-studio", "Studio", true),
      environment("env-laptop", "Laptop", false),
      environment("env-desk", "Desk", true),
    ]),
  ).toEqual([
    { environmentId: "env-desk", label: "Desk", connectionState: "connected" },
    { environmentId: "env-studio", label: "Studio", connectionState: "connected" },
  ]);
});

it("keeps Labels reachable with no rows and targets the selected environment or an explicit environment choice", () => {
  const onEditLabelFilters = vi.fn();
  const environments = homeListFilterEnvironments([
    environment("primary", "Desk", true),
    environment("remote", "Remote", true),
  ]);
  const props = {
    environments,
    projects: [],
    selectedEnvironmentId: null,
    selectedProjectKey: null,
    onEnvironmentChange: vi.fn(),
    onProjectChange: vi.fn(),
    onEditLabelFilters,
  };
  const labels = buildHomeListFilterMenuItems(props).find((item) => item.id === "labels")!;
  expect("items" in labels).toBe(true);
  if (!("items" in labels)) throw new Error("Expected environment choices");
  const remoteChoice = labels.items.find((item) => item.id === "labels:remote")!;
  if (!("onPress" in remoteChoice)) throw new Error("Expected label action");
  remoteChoice.onPress();
  expect(onEditLabelFilters).toHaveBeenLastCalledWith("remote");
  const selected = buildHomeListFilterMenuItems({
    ...props,
    selectedEnvironmentId: "remote" as EnvironmentId,
  }).find((item) => item.id === "labels")!;
  if (!("onPress" in selected)) throw new Error("Expected selected environment action");
  selected.onPress();
  expect(onEditLabelFilters).toHaveBeenLastCalledWith("remote");
  const single = buildHomeListFilterMenuItems({
    ...props,
    environments: environments.slice(1),
  }).find((item) => item.id === "labels")!;
  if (!("onPress" in single)) throw new Error("Expected sole environment action");
  single.onPress();
  expect(onEditLabelFilters).toHaveBeenLastCalledWith("remote");
});

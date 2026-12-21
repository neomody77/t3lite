import type { ThreadLabelSummary } from "@t3tools/client-runtime/thread-tags";
import type { EnvironmentId } from "@t3tools/contracts";
import * as Arr from "effect/Array";
import * as Order from "effect/Order";

import { msg } from "gt-react-native";

import type { AppBarMenuItem } from "../../components/ui/AppBar.types";
import { m, type MessageResolver } from "../../i18n/messages";
import type { WorkspaceEnvironment } from "../../state/workspaceModel";

export interface HomeListFilterMenuEnvironment {
  readonly environmentId: EnvironmentId;
  readonly label: string;
}

export function homeListFilterEnvironments(environments: ReadonlyArray<WorkspaceEnvironment>) {
  return Arr.sort(
    environments
      .filter((environment) => environment.isEnabled)
      .map((environment) => ({
        environmentId: environment.environmentId,
        label: environment.environmentLabel,
        connectionState: environment.connectionState,
      })),
    Order.mapInput(Order.String, (environment: { readonly label: string }) => environment.label),
  );
}

export interface HomeListFilterMenuProject {
  readonly key: string;
  readonly label: string;
}

export function buildHomeListFilterMenuItems(
  props: {
    readonly environments: ReadonlyArray<HomeListFilterMenuEnvironment>;
    readonly projects: ReadonlyArray<HomeListFilterMenuProject>;
    readonly selectedEnvironmentId: EnvironmentId | null;
    readonly selectedProjectKey: string | null;
    readonly onEnvironmentChange: (environmentId: EnvironmentId | null) => void;
    readonly onProjectChange: (projectKey: string | null) => void;
    readonly onEditLabelFilters: (environmentId: EnvironmentId) => void;
    readonly labels?: ReadonlyArray<ThreadLabelSummary>;
    readonly activeTag?: string | null;
    readonly onSelectTag?: (tag: string | null) => void;
  },
  resolve: MessageResolver = m,
): AppBarMenuItem[] {
  const items: AppBarMenuItem[] = [
    {
      id: "environment",
      title: resolve(msg("Environment", { $context: "filter menu heading" })),
      items: [
        {
          id: "environment:all",
          title: resolve(msg("All environments")),
          subtitle: resolve(msg("Show threads from every environment")),
          selected: props.selectedEnvironmentId === null,
          onPress: () => props.onEnvironmentChange(null),
        },
        ...props.environments.map((environment) => ({
          id: `environment:${environment.environmentId}`,
          title: environment.label,
          selected: props.selectedEnvironmentId === environment.environmentId,
          onPress: () => props.onEnvironmentChange(environment.environmentId),
        })),
      ],
    },
  ];

  if (props.projects.length > 0) {
    items.push({
      id: "project",
      title: resolve(msg("Project", { $context: "filter menu heading" })),
      items: [
        {
          id: "project:all",
          title: resolve(msg("All projects")),
          subtitle: resolve(msg("Show threads from every project")),
          selected: props.selectedProjectKey === null,
          onPress: () => props.onProjectChange(null),
        },
        ...props.projects.map((project) => ({
          id: `project:${project.key}`,
          title: project.label,
          selected: props.selectedProjectKey === project.key,
          onPress: () => props.onProjectChange(project.key),
        })),
      ],
    });
  }

  const filterEnvironment =
    props.selectedEnvironmentId === null
      ? props.environments.length === 1
        ? props.environments[0]
        : undefined
      : props.environments.find(
          (environment) => environment.environmentId === props.selectedEnvironmentId,
        );
  const labelOptions = props.labels ?? [];
  const activeTag = props.activeTag ?? null;
  if (labelOptions.length > 0 || activeTag !== null) {
    items.push({
      id: "labels",
      title: resolve(msg("Labels")),
      items: [
        ...(activeTag !== null
          ? [
              {
                id: "labels:clear",
                title: resolve(msg("All labels")),
                selected: false,
                onPress: () => props.onSelectTag?.(null),
              },
            ]
          : []),
        ...labelOptions.map((label) => ({
          id: `label:${label.tag}`,
          title: label.isFolder ? `📁 ${label.tag}` : `#${label.tag}`,
          subtitle: String(label.count),
          selected: activeTag === label.tag,
          onPress: () => props.onSelectTag?.(activeTag === label.tag ? null : label.tag),
        })),
        ...(filterEnvironment
          ? [
              {
                id: "labels:manage",
                title: resolve(msg("Manage labels & folders…")),
                onPress: () => props.onEditLabelFilters(filterEnvironment.environmentId),
              },
            ]
          : props.environments.map((environment) => ({
              id: `labels:${environment.environmentId}`,
              title: environment.label,
              onPress: () => props.onEditLabelFilters(environment.environmentId),
            }))),
      ],
    });
  } else {
    items.push({
      id: "labels",
      title: resolve(msg("Labels…")),
      ...(filterEnvironment
        ? {
            onPress: () => props.onEditLabelFilters(filterEnvironment.environmentId),
          }
        : {
            items: props.environments.map((environment) => ({
              id: `labels:${environment.environmentId}`,
              title: environment.label,
              onPress: () => props.onEditLabelFilters(environment.environmentId),
            })),
          }),
    });
  }

  return items;
}

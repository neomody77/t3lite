import { createFileRoute } from "@tanstack/react-router";

import { PluginsSettings } from "../components/settings/PluginsSettings";

function SettingsPluginsRoute() {
  const search = Route.useSearch();
  const navigate = Route.useNavigate();

  return (
    <PluginsSettings
      selectedPluginId={search.plugin}
      selectedEnvironmentId={search.env}
      onSelectPlugin={(environmentId, pluginId) => {
        void navigate({
          search: (prev) => ({
            ...prev,
            plugin: pluginId,
            env: environmentId,
          }),
        });
      }}
      onBackToList={() => {
        void navigate({
          search: (prev) => {
            const { plugin: _plugin, env: _env, ...rest } = prev;
            return rest;
          },
        });
      }}
    />
  );
}

export const Route = createFileRoute("/_chat/settings/plugins")({
  validateSearch: (raw: Record<string, unknown>) => ({
    ...(typeof raw.plugin === "string" && raw.plugin.trim() ? { plugin: raw.plugin.trim() } : {}),
    ...(typeof raw.env === "string" && raw.env.trim() ? { env: raw.env.trim() } : {}),
  }),
  component: SettingsPluginsRoute,
});

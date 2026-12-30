import { createFileRoute } from "@tanstack/react-router";

import { SkillsSettings } from "../components/settings/SkillsSettings";

function SettingsSkillsRoute() {
  const search = Route.useSearch();
  const navigate = Route.useNavigate();

  return (
    <SkillsSettings
      selectedSkillId={search.skill}
      selectedEnvironmentId={search.env}
      onSelectSkill={(environmentId, skillId) => {
        void navigate({
          search: (prev) => ({
            ...prev,
            skill: skillId,
            env: environmentId,
          }),
        });
      }}
      onBackToList={() => {
        void navigate({
          search: (prev) => {
            const { skill: _skill, env: _env, ...rest } = prev;
            return rest;
          },
        });
      }}
    />
  );
}

export const Route = createFileRoute("/_chat/settings/skills")({
  validateSearch: (raw: Record<string, unknown>) => ({
    ...(typeof raw.skill === "string" && raw.skill.trim() ? { skill: raw.skill.trim() } : {}),
    ...(typeof raw.env === "string" && raw.env.trim() ? { env: raw.env.trim() } : {}),
  }),
  component: SettingsSkillsRoute,
});

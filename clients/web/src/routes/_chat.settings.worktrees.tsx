import { createFileRoute, redirect } from "@tanstack/react-router";

export const Route = createFileRoute("/_chat/settings/worktrees")({
  beforeLoad: () => {
    throw redirect({ to: "/settings/general", replace: true });
  },
});

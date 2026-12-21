import { createFileRoute, redirect } from "@tanstack/react-router";

export const Route = createFileRoute("/_chat/settings/source-control")({
  beforeLoad: () => {
    throw redirect({ to: "/settings/general", replace: true });
  },
});

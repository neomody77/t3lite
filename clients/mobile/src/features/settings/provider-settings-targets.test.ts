import { EnvironmentId } from "@t3tools/contracts";
import { expect, it } from "vite-plus/test";
import type { EnvironmentPresentation } from "../../state/environments";
import { providerSettingsTargets } from "./provider-settings-targets";

it("keeps configured providers through browser return without widening the selection", () => {
  const environmentId = EnvironmentId.make("studio");
  const target = {
    environmentId,
    entry: { enabled: true },
    connection: { phase: "connected" },
    serverConfig: {},
  } as EnvironmentPresentation;
  for (const phase of ["connected", "connecting", "reconnecting", "offline"] as const) {
    const current = { ...target, connection: { ...target.connection, phase } };
    expect(providerSettingsTargets([current], null)).toEqual([current]);
    expect(providerSettingsTargets([current], new Set([environmentId]))).toEqual([current]);
    expect(providerSettingsTargets([current], new Set())).toEqual([]);
    expect(providerSettingsTargets([{ ...current, serverConfig: null }], null)).toEqual([]);
    expect(
      providerSettingsTargets([{ ...current, entry: { ...target.entry, enabled: false } }], null),
    ).toEqual([]);
    expect(
      providerSettingsTargets(
        [{ ...current, connection: { ...current.connection, awaitingApproval: true } }],
        null,
      ),
    ).toEqual([]);
  }
  expect(
    providerSettingsTargets(
      [{ ...target, connection: { ...target.connection, phase: "error" } }],
      null,
    ),
  ).toEqual([]);
});

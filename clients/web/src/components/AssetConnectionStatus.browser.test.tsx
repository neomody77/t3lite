import { RegistryContext } from "@effect/atom-react";
import { AuthStandardClientScopes } from "@t3tools/contracts";
import { AsyncResult, Atom, AtomRegistry } from "effect/reactivity";
import { expect, it, vi } from "vite-plus/test";
import { act, render } from "../../test/render";
import { AssetConnectionStatus } from "./AssetConnectionStatus";
import { PrimaryAssetSession } from "./PrimaryAssetSession";

const rtc = vi.hoisted(() => ({
  start: vi.fn(),
  stop: vi.fn(),
  state: "inactive",
  notify: vi.fn(),
  primary: "local",
  http: window.location.origin,
  ws: window.location.origin.replace(/^http/, "ws"),
  auth: null as unknown,
}));
vi.mock("../rtc/session", () => ({
  startAssetSession: (id: string) => {
    rtc.start(id);
    return rtc.stop;
  },
  getAssetState: () => rtc.state,
  subscribeAssetSession: (notify: () => void) => {
    rtc.notify.mockImplementation(notify);
    return () => {
      rtc.notify.mockReset();
    };
  },
}));
vi.mock("../state/environments", () => ({ usePrimaryEnvironmentId: () => rtc.primary }));
vi.mock("../state/session", () => ({
  environmentSession: { sessionStateAtom: () => rtc.auth },
}));
vi.mock("../environments/primary/target", () => ({
  readPrimaryEnvironmentTarget: () => ({
    source: "configured",
    target: { httpBaseUrl: rtc.http, wsBaseUrl: rtc.ws },
  }),
}));

it("keeps the authorized primary session through reconnects and stops on logout or unmount", async () => {
  const owner = {
    authenticated: true,
    permissions: AuthStandardClientScopes,
    sessionMethod: "browser-session-cookie",
  };
  const registry = AtomRegistry.make();
  const auth = Atom.make<unknown>(AsyncResult.initial());
  rtc.auth = auth;
  const view = () => (
    <RegistryContext.Provider value={registry}>
      <PrimaryAssetSession />
    </RegistryContext.Provider>
  );
  await using screen = await render(view(), { router: false });
  async function update(result: unknown) {
    await screen.rerender(view());
    await act(() => {
      registry.set(auth, result);
    });
  }
  await update(AsyncResult.success({ ...owner, permissions: [] }));
  await update(AsyncResult.success({ ...owner, sessionMethod: "bearer-access-token" }));
  rtc.http = "https://other.invalid";
  await update(AsyncResult.success(owner));
  rtc.http = window.location.origin;
  rtc.ws = "wss://other.invalid";
  await update(AsyncResult.success(owner));
  expect(rtc.start).not.toHaveBeenCalled();
  rtc.ws = window.location.origin.replace(/^http/, "ws");
  await update(AsyncResult.success(owner));
  expect(rtc.start).toHaveBeenCalledWith("local");
  await update(AsyncResult.initial());
  await update(AsyncResult.fail(new Error("network")));
  await update(AsyncResult.success(owner));
  expect(rtc.start).toHaveBeenCalledTimes(1);
  expect(rtc.stop).not.toHaveBeenCalled();
  await update(AsyncResult.success({ authenticated: false }));
  expect(rtc.stop).toHaveBeenCalledTimes(1);
  await update(AsyncResult.success(owner));
  await screen.unmount();
  expect(rtc.stop).toHaveBeenCalledTimes(2);
});

it("reports only the attachment channel and removes the row when inactive", async () => {
  await using screen = await render(<AssetConnectionStatus />);
  expect(screen.container.childElementCount).toBe(0);
  for (const [state, label] of Object.entries({
    connecting: "Trying direct connection",
    direct: "Direct",
    relay: "Relay connection, speed limited",
    reconnecting: "Reconnecting",
    offline: "Disconnected",
  })) {
    rtc.state = state;
    await act(() => {
      rtc.notify();
    });
    expect(screen.container.querySelector('[role="status"]')?.textContent).toBe(
      `Attachments · ${label}`,
    );
  }
  rtc.state = "inactive";
  await act(() => {
    rtc.notify();
  });
  expect(screen.container.childElementCount).toBe(0);
});

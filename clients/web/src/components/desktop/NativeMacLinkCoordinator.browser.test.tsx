import * as Exit from "effect/Exit";
import { beforeEach, expect, it, vi } from "vite-plus/test";

import { render } from "../../../test/render";

const state = vi.hoisted(() => ({
  confirm: vi.fn(async (_message: string) => true),
  connectPairing: vi.fn(
    async (_input: { pairingUrl: string }) =>
      Exit.succeed(undefined) as Exit.Exit<void, Error>,
  ),
  toastAdd: vi.fn(),
}));

vi.mock(import("../../confirmDialog"), async (original) => ({
  ...(await original()),
  requestConfirmDialog: state.confirm,
}));
vi.mock(import("../../connection/onboarding"), async (original) => ({
  ...(await original()),
  connectPairing: "connectPairing" as never,
}));
vi.mock(import("../../state/use-atom-command"), async (original) => {
  const actual = await original();
  return {
    ...actual,
    useAtomCommand: ((command: unknown, options: never) =>
      command === "connectPairing"
        ? state.connectPairing
        : actual.useAtomCommand(command as never, options)) as never,
  };
});
vi.mock(import("../ui/toast"), async (original) => {
  const actual = await original();
  return {
    ...actual,
    toastManager: {
      ...actual.toastManager,
      add: state.toastAdd,
    },
  };
});

import { AppAtomRegistryProvider } from "../../rpc/atomRegistry";
import { NativeMacLinkCoordinator } from "./NativeMacLinkCoordinator";

const tailcatLink =
  "t3lite://tailcat?address=tcFixtureAddr&environmentId=env-1&pairingCode=ABCD1234&port=3773&v=1";

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

beforeEach(() => {
  vi.clearAllMocks();
  state.confirm.mockResolvedValue(true);
});

async function mountNativeMacCoordinator() {
  let deliver: ((url: string) => void) | undefined;
  const previous = window.__t3NativeMac;
  window.__t3NativeMac = {
    platform: "darwin",
    tailcat: {} as never,
    secrets: {} as never,
    shell: {
      openExternal: async () => true,
      pickFolder: async () => null,
      onOpenUrl: (listener) => {
        deliver = listener;
        return () => {
          deliver = undefined;
        };
      },
      isFullscreen: () => false,
      onFullscreenChange: () => () => undefined,
      startWindowDrag: () => undefined,
      toggleMaximize: () => undefined,
    },
  };
  await using stack = new AsyncDisposableStack();
  stack.defer(() => {
    if (previous === undefined) {
      delete window.__t3NativeMac;
    } else {
      window.__t3NativeMac = previous;
    }
  });
  stack.use(
    await render(
      <AppAtomRegistryProvider>
        <NativeMacLinkCoordinator />
      </AppAtomRegistryProvider>,
    ),
  );
  const mounted = stack.move();
  return {
    deliver: (url: string) => deliver?.(url),
    [Symbol.asyncDispose]: () => mounted.disposeAsync(),
  };
}

it("shows a loading dialog while pairing a Tailcat link and clears it on success", async () => {
  const gate = deferred<Exit.Exit<void, Error>>();
  state.connectPairing.mockImplementationOnce(() => gate.promise);

  await using host = await mountNativeMacCoordinator();
  host.deliver(tailcatLink);

  await vi.waitFor(() => {
    expect(document.body.textContent).toContain("Connecting to environment");
    expect(document.body.textContent).toContain("Establishing Tailcat tunnel on port 3773…");
    expect(document.querySelector('[role="status"]')).not.toBeNull();
  });

  gate.resolve(Exit.succeed(undefined));

  await vi.waitFor(() => {
    expect(document.body.textContent).not.toContain("Connecting to environment");
    expect(state.toastAdd).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "success",
        title: "Backend added",
      }),
    );
  });
});

it("clears the loading dialog and shows an error toast when pairing fails", async () => {
  const gate = deferred<Exit.Exit<void, Error>>();
  state.connectPairing.mockImplementationOnce(() => gate.promise);

  await using host = await mountNativeMacCoordinator();
  host.deliver(tailcatLink);

  await vi.waitFor(() => {
    expect(document.body.textContent).toContain("Connecting to environment");
  });

  gate.resolve(Exit.die(new Error("timeout")));

  await vi.waitFor(() => {
    expect(document.body.textContent).not.toContain("Connecting to environment");
    expect(state.toastAdd).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "error",
        title: "Could not add backend",
      }),
    );
  });
});

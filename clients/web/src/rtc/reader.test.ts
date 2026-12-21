import { afterEach, expect, it, vi } from "vite-plus/test";
import { installReader } from "./session";

function setup() {
  const location = new URL("https://app.test/thread");
  const active = {
    scriptURL: location.origin + "/t3lite-assets-sw.js",
    state: "activated",
    postMessage: vi.fn(),
  };
  const registration = { active, scope: location.origin + "/" };
  const sw = {
    controller: null as typeof active | null,
    getRegistration: vi.fn(async () => registration),
    register: vi.fn(async () => registration),
  };
  vi.stubGlobal("navigator", { serviceWorker: sw });
  vi.stubGlobal("location", location);
  return { active, sw, registration, owner: new AbortController() };
}

afterEach(() => vi.unstubAllGlobals());

it.each(["activated", "activating"])(
  "asks an %s reader to claim a missed navigation once",
  async (state) => {
    const { active, owner } = setup();
    active.state = state;
    await installReader(owner.signal);
    expect(active.postMessage).toHaveBeenCalledExactlyOnceWith("t3lite:claim-reader:v1");
  },
);

it("does not replace another root service worker", async () => {
  const { active, sw, owner } = setup();
  active.scriptURL = "https://app.test/other.js";
  await installReader(owner.signal);
  expect(sw.register).not.toHaveBeenCalled();
  expect(active.postMessage).not.toHaveBeenCalled();
});

it.each(["controlled", "different scope", "aborted", "retired"])(
  "skips claim after registration when %s",
  async (reason) => {
    const { active, sw, owner, registration } = setup();
    sw.register.mockImplementationOnce(async () => {
      if (reason === "controlled") sw.controller = active;
      if (reason === "different scope") registration.scope += "other/";
      if (reason === "aborted") owner.abort();
      if (reason === "retired") active.state = "redundant";
      return registration;
    });
    await installReader(owner.signal);
    expect(active.postMessage).not.toHaveBeenCalled();
  },
);

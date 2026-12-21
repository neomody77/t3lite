import { EnvironmentId, type ServerConfig } from "@t3tools/contracts";
import { page, userEvent } from "vite-plus/test/browser";
import { describe, expect, it, vi } from "vite-plus/test";

import { render } from "../../../test/render";

const TEST_ENV_ID = EnvironmentId.make("env-wiki-test");

const readPluginPageMock = vi.hoisted(() => {
  const fixtureHtml = `<!doctype html>
<html>
  <head>
    <style>
      html, body { margin: 0; padding: 0; }
      .sidebar-top { padding: 12px; }
      .brand-row {
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 8px;
        min-height: 28px;
        padding-left: max(0px, calc(var(--t3-sidebar-inset-left, 0px) - 12px));
      }
      .brand-title {
        min-width: 0;
        font-size: 14px;
        font-weight: 600;
      }
    </style>
  </head>
  <body>
    <div class="sidebar-top">
      <div class="brand-row">
        <span class="brand-title">Wiki</span>
      </div>
    </div>
    <script>
      (function () {
        function report() {
          requestAnimationFrame(function () {
            var inset = getComputedStyle(document.documentElement)
              .getPropertyValue("--t3-sidebar-inset-left")
              .trim();
            var brandLeft = Math.round(
              document.querySelector(".brand-title").getBoundingClientRect().left,
            );
            window.parent.postMessage({ __t3Test: 1, inset: inset, brandLeft: brandLeft }, "*");
          });
        }
        function applyTheme(theme) {
          if (!theme || !theme.variables) return;
          Object.keys(theme.variables).forEach(function (k) {
            if (k.indexOf("--") === 0 && typeof theme.variables[k] === "string") {
              document.documentElement.style.setProperty(k, theme.variables[k]);
            }
          });
        }
        window.addEventListener("message", function (event) {
          var msg = event.data;
          if (!msg || typeof msg !== "object" || msg.__t3Plugin !== 1) return;
          if (msg.type === "context" && msg.context && msg.context.theme) {
            applyTheme(msg.context.theme);
            report();
          } else if (msg.type === "theme" && msg.theme) {
            applyTheme(msg.theme);
            report();
          }
        });
        window.parent.postMessage({ __t3Plugin: 1, type: "ready", pluginId: "wiki", pageId: "wiki" }, "*");
      })();
    </script>
  </body>
</html>`;
  return vi.fn(async () => ({
    _tag: "Success" as const,
    value: { html: fixtureHtml, title: "Wiki" },
  }));
});

vi.mock(import("@tanstack/react-router"), async (original) => {
  const actual = await original();
  return { ...actual, useNavigate: () => vi.fn() };
});

vi.mock(import("../../hooks/useHandleNewThread"), async (original) => ({
  ...(await original()),
  useHandleNewThread: (() => ({ handleNewThread: vi.fn(), defaultProjectRef: null })) as never,
}));

vi.mock(import("../../hooks/useHtmlRenderTheme"), async (original) => ({
  ...(await original()),
  useHtmlRenderTheme: () => ({ appearance: "light" as const, variables: {} }),
}));

vi.mock(import("../../state/entities"), async (original) => ({
  ...(await original()),
  useProjects: () => [],
}));

vi.mock(import("../../state/environments"), async (original) => ({
  ...(await original()),
  useEnvironments: (() => ({ environments: [] })) as never,
}));

vi.mock(import("../../state/use-atom-command"), async (original) => ({
  ...(await original()),
  useAtomCommand: (() => readPluginPageMock) as never,
}));

vi.mock(import("../../state/server"), async (original) => {
  const actual = await original();
  const { Atom } = await import("effect/reactivity");
  const { EnvironmentId: EnvId, PluginId: PId } = await import("@t3tools/contracts");
  const configs = new Map<EnvironmentId, ServerConfig>([
    [
      EnvId.make("env-wiki-test"),
      {
        plugins: [
          {
            id: PId.make("wiki"),
            name: "Wiki",
            enabled: true,
            config: {},
            sidebarPages: [{ id: "wiki", title: "Wiki", icon: "book" }],
          },
        ],
      } as unknown as ServerConfig,
    ],
  ]);
  return {
    ...actual,
    environmentServerConfigsAtom: Atom.make(configs),
  };
});

import { SidebarProvider, SidebarTrigger } from "../ui/sidebar";
import { PluginPageView } from "./PluginPageView";

describe("PluginPageView sidebar titlebar inset", () => {
  it("forwards --t3-sidebar-inset-left so Wiki title clears the collapsed sidebar trigger", async () => {
    await page.viewport(1280, 800);
    const reports: Array<{ inset: string; brandLeft: number }> = [];
    const onMessage = (event: MessageEvent) => {
      const data = event.data;
      if (data && typeof data === "object" && data.__t3Test === 1) {
        reports.push({ inset: String(data.inset), brandLeft: Number(data.brandLeft) });
      }
    };
    window.addEventListener("message", onMessage);
    try {
      await using screen = await render(
        <SidebarProvider defaultOpen>
          <SidebarTrigger aria-label="Toggle main sidebar" />
          <div className="h-[600px] w-full">
            <PluginPageView pluginId="wiki" environmentId={TEST_ENV_ID} pageId="wiki" />
          </div>
        </SidebarProvider>,
      );

      await vi.waitFor(() => {
        expect(reports.length).toBeGreaterThan(0);
        expect(reports.at(-1)).toEqual({ inset: "0px", brandLeft: 12 });
      });

      const trigger = screen.getByRole("button", { name: "Toggle main sidebar" });
      await userEvent.click(trigger);

      await vi.waitFor(() => {
        const last = reports.at(-1);
        expect(last?.inset).toBe("52px");
        expect(last?.brandLeft).toBeGreaterThanOrEqual(52);
      });

      await userEvent.click(trigger);

      await vi.waitFor(() => {
        expect(reports.at(-1)).toEqual({ inset: "0px", brandLeft: 12 });
      });
    } finally {
      window.removeEventListener("message", onMessage);
    }
  });
});

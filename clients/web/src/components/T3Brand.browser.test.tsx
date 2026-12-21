import "~/index.css";
import { expect, it } from "vite-plus/test";
import { EnvironmentId, ProviderInstanceId, ThreadId, TurnItemId } from "@t3tools/contracts";
import * as DateTime from "effect/DateTime";
import { render } from "../../test/render";
import appIconUrl from "../../../../assets/t3lite/apple-touch-icon.png";
import markUrl from "../../../../assets/t3lite/widget-template-1024.png";
import { SidebarBrandMark } from "./sidebar/SidebarChrome";
import { StandalonePageHeader } from "./ui/standalone-page";
import { ToolActivityIconView } from "./chat/TimelineToolActivityIcon";
import { TimelineRowCtx, type TimelineRowSharedState } from "./chat/timelineRowContext";
import { V2LifecycleRow } from "./chat/V2LifecycleRow";

it("renders the t3lite app icon and tintable timeline glyph at their intended sizes", async () => {
  await using screen = await render(
    <>
      <div className="flex h-7 items-center">
        <SidebarBrandMark onBackdrop={false} />
      </div>
      <div className="flex h-7 items-center bg-foreground">
        <SidebarBrandMark onBackdrop />
      </div>
      <StandalonePageHeader title="Pair" description="Local" />
      <TimelineRowCtx value={{ resolvedTheme: "light" } as TimelineRowSharedState}>
        <ToolActivityIconView
          icon={undefined}
          fallbackName="t3-code"
          className="size-4"
          muted={false}
        />
        <V2LifecycleRow
          item={{
            type: "thread_created",
            id: TurnItemId.make("created"),
            threadId: ThreadId.make("parent"),
            targetThreadId: ThreadId.make("child"),
            targetRunId: null,
            targetProviderInstanceId: ProviderInstanceId.make("local"),
            targetModel: "local",
            runId: null,
            nodeId: null,
            providerThreadId: null,
            providerTurnId: null,
            nativeItemRef: null,
            parentItemId: null,
            ordinal: 0,
            status: "completed",
            title: null,
            startedAt: null,
            completedAt: null,
            updatedAt: DateTime.makeUnsafe("2026-01-01T00:00:00Z"),
          }}
          environmentId={EnvironmentId.make("local")}
          runs={[]}
          onOpenThread={() => {}}
        />
      </TimelineRowCtx>
    </>,
  );
  const root = screen.container;
  const icons = [...root.querySelectorAll("img")];
  await Promise.all(icons.map((icon) => icon.decode()));
  const mask = new Image();
  mask.src = markUrl;
  await mask.decode();
  expect(mask.naturalWidth).toBe(1024);
  expect(icons.map((icon) => icon.src)).toEqual(
    [appIconUrl, appIconUrl].map((url) => new URL(url, document.baseURI).href),
  );
  expect(icons.map((icon) => icon.width)).toEqual([16, 20]);
  await expect.element(screen.getByRole("img", { name: "t3lite" })).toBeVisible();
  const marks = [...root.querySelectorAll("span")].filter((el) =>
    getComputedStyle(el).maskImage.includes(markUrl),
  );
  expect(marks.map((mark) => mark.offsetWidth)).toEqual([16, 16, 16]);
  for (const mark of marks) {
    const style = getComputedStyle(mark);
    expect(style.maskSize.split(" ")[0]).toBe("165%");
    expect(style.backgroundColor).toBe(style.color);
  }
});

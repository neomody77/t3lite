import { EnvironmentId, ThreadId } from "@t3tools/contracts";
import { type ReactNode, isValidElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it, vi } from "vite-plus/test";
import type { SelectableMarkdownTextProps } from "../../native/SelectableMarkdownText.types";
import { NativeAgentPrompt, NativeAgentReply } from "./NativeAgentMessages";

const markdown = vi.hoisted(() => vi.fn((props: SelectableMarkdownTextProps) => props.markdown));
vi.mock("../../native/SelectableMarkdownText", () => ({ SelectableMarkdownText: markdown }));
vi.mock("react-native", () => ({
  Platform: { OS: "android" },
  View: ({ children }: { children: ReactNode }) => children,
  Pressable: "button",
}));
vi.mock("expo-haptics", () => ({}));
vi.mock("../../components/ui/AppText", () => ({ AppText: "span" }));
vi.mock("../../components/ui/AppSymbol", () => ({ SymbolView: () => null }));
vi.mock("../../components/ui/Button", () => ({
  Button: () => {
    throw Error("Unexpected action");
  },
}));
vi.mock("../../components/ui/useAndroidControlSizing", () => ({
  useAndroidControlSizing: () => ({ buttonSize: 40, smallIconSize: 18 }),
}));
vi.mock("../../lib/mobileTheme", () => ({
  flattenThemeColor: () => "#000000",
  themeColorWithContrast: () => "#ffffff",
}));
vi.mock("../../lib/fontFamilies", () => ({ FONT_FAMILIES: { regular: "Regular", bold: "Bold" } }));
vi.mock("../../lib/appearancePreferences", () => ({
  resolveNativeMarkdownTypography: () => ({ fontSize: 16, lineHeight: 24 }),
}));
vi.mock("../settings/appearance/AppearancePreferencesProvider", () => ({
  useAppearancePreferences: () => ({
    appearance: { baseFontSize: 16 },
    themeVariables: { "--color-md-body": "#112233", "--color-user-bubble-foreground": "#ffffff" },
  }),
}));
vi.mock("./CollapsibleUserMessageBody", () => ({
  CollapsibleUserMessageBody: ({
    children,
    collapsible,
    expanded,
  }: {
    children: ReactNode;
    collapsible: boolean;
    expanded: boolean;
  }) => <section data-fold={collapsible && !expanded}>{children}</section>,
}));
vi.mock("./CopyTextButton", () => ({
  CopyTextButton: ({ text, buttonSize }: { text: string; buttonSize: number }) => (
    <button data-size={buttonSize}>{text}</button>
  ),
}));
const ids = { environmentId: EnvironmentId.make("local"), threadId: ThreadId.make("child") };

it.each([NativeAgentPrompt, NativeAgentReply])(
  "renders read-only selectable markdown and local image replacements in %s",
  async (Message) => {
    markdown.mockClear();
    const text = "![alt](https://example.invalid/p.png)\n\n```ts\nconst a = 1;\n```";
    const html = renderToStaticMarkup(<Message {...ids} text={text} />);
    const prompt = Message === NativeAgentPrompt;
    expect(html.match(/<button/g)).toHaveLength(1);
    expect(html).toContain(`data-size="${prompt ? 28 : 40}">${text}</button>`);
    if (prompt) expect(html).toContain('data-fold="true"');
    const props = markdown.mock.calls[0]![0];
    expect(props.markdown).toContain("```ts");
    expect(props.textStyle.color).toBe(prompt ? "#ffffff" : "#112233");
    expect(Boolean(props.preserveSoftBreaks)).toBe(prompt);
    expect(props.onCiteText).toBeUndefined();
    expect(props.onTaskListItemPress).toBeUndefined();
    expect(props.onImagePress).toBeUndefined();
    const image = { href: "https://example.invalid/p.png", alt: "alt", title: null };
    expect(isValidElement(props.renderImage?.(image))).toBe(true);
    expect((await props.resolveImageSource?.(image))?.uri).toMatch(/^data:image\//);
  },
);

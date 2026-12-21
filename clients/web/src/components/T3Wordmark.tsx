import markUrl from "../../../../assets/t3lite/widget-template-1024.png";

/** The 606px-wide glyph is centered on a transparent 1024px canvas. */
export function T3Wordmark({ className }: { readonly className: string }) {
  return (
    <span
      aria-hidden="true"
      className={className}
      style={{
        display: "inline-block",
        backgroundColor: "currentColor",
        mask: `url("${markUrl}") center / 165% no-repeat`,
      }}
    />
  );
}

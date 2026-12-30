import { signedAssetThumbnailUrl } from "@t3tools/client-runtime/state/assets";
import { ImageIcon, PlayIcon } from "lucide-react";
import { createContext, useState } from "react";
import { cn } from "~/lib/utils";

export const HistoryMediaContext = createContext(false);

export function historyCoverUrl(src: string | null | undefined) {
  if (!src) return undefined;
  if (/^(?:blob:|data:image\/)/i.test(src)) return src;
  return signedAssetThumbnailUrl(src) ?? undefined;
}

export function HistoryMediaCover(props: {
  src: string | null | undefined;
  name: string;
  className: string;
  video?: boolean;
}) {
  const [failed, setFailed] = useState<string>();
  const url = historyCoverUrl(props.src);
  const Icon = props.video ? PlayIcon : ImageIcon;
  if (!url || failed === url) {
    return (
      <span
        className={cn(
          props.className,
          "inline-flex max-w-full items-center justify-center gap-2 rounded-lg bg-muted px-2 py-2 text-xs text-muted-foreground",
        )}
      >
        <Icon className="size-4 shrink-0" aria-hidden />
        <span className="min-w-0 truncate">{props.name}</span>
      </span>
    );
  }
  const image = (
    <img
      src={url}
      alt={props.name}
      decoding="async"
      loading="lazy"
      draggable={false}
      className={props.className}
      onError={() => setFailed(url)}
    />
  );
  if (!props.video) return image;
  return (
    <span className="relative inline-block size-full max-w-full align-middle">
      {image}
      <PlayIcon
        aria-hidden
        className="pointer-events-none absolute bottom-2 start-2 size-7 rounded-full bg-black/60 p-1.5 text-white"
      />
    </span>
  );
}

import { useGT } from "gt-react";
import { Tooltip, TooltipPopup, TooltipTrigger } from "./ui/tooltip";

export function ThreadTagBadges({ tags }: { tags: readonly string[] }) {
  const gt = useGT();
  if (tags.length === 0) return null;
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <span
            className="inline-flex min-w-0 max-w-[40%] shrink items-center gap-1 overflow-hidden text-2xs text-muted-foreground"
            aria-label={gt("Labels: {labels}", { labels: tags.join(", ") })}
          />
        }
      >
        <span className="max-w-24 truncate rounded-sm bg-muted px-1 py-0.5">{tags[0]}</span>
        {tags.length > 1 ? <span className="shrink-0">+{tags.length - 1}</span> : null}
      </TooltipTrigger>
      <TooltipPopup>{tags.join(", ")}</TooltipPopup>
    </Tooltip>
  );
}

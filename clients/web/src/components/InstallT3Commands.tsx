import { T } from "gt-react";
import { cn } from "~/lib/utils";

import { CommandBlock } from "./CommandBlock";

/** Setup command to generate a pairing link on a T3Lite server machine. */
export function InstallT3Commands({
  command,
  className,
}: {
  readonly command: string;
  readonly className?: string;
}) {
  return (
    <div className={cn("space-y-2", className)}>
      <CommandBlock command={command} />
      <p className="text-xs text-muted-foreground">
        <T>Start your T3Lite server and run this command on that machine to generate a pairing link.</T>
      </p>
    </div>
  );
}

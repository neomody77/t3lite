import { useGT } from "gt-react";
import { RefreshCwIcon } from "lucide-react";
import { useState } from "react";
import { Button } from "../ui/button";
import { ThreadDetailsSection } from "./ThreadDetailsSection";

interface BoardMessage {
  readonly threadId: string;
  readonly seq: number;
  readonly id: string;
  readonly sender: string;
  readonly mentions?: ReadonlyArray<string>;
  readonly text: string;
  readonly group?: string;
  readonly createdAt: string;
}

export function ThreadBoardSection({ threadId }: { readonly threadId: string }) {
  const gt = useGT();
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [messages, setMessages] = useState<ReadonlyArray<BoardMessage> | null>(null);

  async function loadBoard() {
    setLoading(true);
    setError(null);
    try {
      const response = await fetch(
        `/api/orchestration/threads/${encodeURIComponent(threadId)}/board?limit=50`,
        { credentials: "same-origin" },
      );
      if (!response.ok) {
        setError(gt("Could not load board"));
        return;
      }
      const data = (await response.json()) as { messages?: ReadonlyArray<BoardMessage> };
      setMessages(Array.isArray(data.messages) ? data.messages : []);
    } catch {
      setError(gt("Could not load board"));
    } finally {
      setLoading(false);
    }
  }

  function toggle() {
    const next = !open;
    setOpen(next);
    if (next && messages === null && !loading) {
      void loadBoard();
    }
  }

  return (
    <ThreadDetailsSection
      headingId="thread-details-board-heading"
      title={gt("Team board")}
      actions={
        <div className="flex items-center gap-1">
          {open ? (
            <Button
              size="icon-xs"
              variant="ghost"
              aria-label={gt("Refresh board")}
              disabled={loading}
              onClick={() => void loadBoard()}
            >
              <RefreshCwIcon className="size-3.5" />
            </Button>
          ) : null}
          <Button size="xs" variant="ghost" onClick={toggle}>
            {open ? gt("Hide") : gt("Show")}
          </Button>
        </div>
      }
    >
      {!open ? null : loading && messages === null ? (
        <p className="text-xs text-muted-foreground">{gt("Loading…")}</p>
      ) : error !== null ? (
        <p className="text-xs text-destructive">{error}</p>
      ) : messages && messages.length > 0 ? (
        <ol className="max-h-64 space-y-2 overflow-y-auto text-xs">
          {messages.map((msg) => (
            <li key={msg.id} className="rounded-md border border-border/60 bg-muted/30 p-2">
              <div className="flex flex-wrap items-center gap-x-1.5 text-2xs text-muted-foreground">
                <span className="font-medium text-foreground">{msg.sender}</span>
                {msg.group ? <span>· {msg.group}</span> : null}
                {msg.mentions && msg.mentions.length > 0 ? (
                  <span>→ {msg.mentions.map((m) => `@${m}`).join(" ")}</span>
                ) : null}
              </div>
              <p className="mt-0.5 whitespace-pre-wrap break-words text-foreground/90">
                {msg.text}
              </p>
            </li>
          ))}
        </ol>
      ) : (
        <p className="text-xs text-muted-foreground">{gt("No board messages yet.")}</p>
      )}
    </ThreadDetailsSection>
  );
}

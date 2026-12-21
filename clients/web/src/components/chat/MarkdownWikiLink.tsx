import type { EnvironmentId } from "@t3tools/contracts";
import type { WikiLink } from "@t3tools/shared/wikiLinks";
import { useAtomValue } from "@effect/atom-react";
import { useNavigate } from "@tanstack/react-router";
import { useGT } from "gt-react";
import { BookOpenIcon } from "lucide-react";

import { environmentServerConfigsAtom } from "~/state/server";
import { ContextChip, ContextChipLabel } from "../ContextChip";
import { Tooltip, TooltipPopup, TooltipTrigger } from "../ui/tooltip";

export function useOpenWikiLink(environmentId: EnvironmentId | null | undefined) {
  const navigate = useNavigate();
  const configs = useAtomValue(environmentServerConfigsAtom);
  return (link: WikiLink) => {
    const wikiEnvs = [...configs.entries()].filter(([, cfg]) =>
      cfg.plugins?.some((plugin) => plugin.id === "wiki"),
    );
    const targetEnvId =
      environmentId && configs.get(environmentId)?.plugins?.some((p) => p.id === "wiki")
        ? environmentId
        : wikiEnvs[0]?.[0];
    const multipleEnvs = wikiEnvs.length > 1;
    const search: Record<string, string> = {
      ...(multipleEnvs && targetEnvId ? { env: targetEnvId } : {}),
      ...(link.space && link.space !== "global" ? { space: link.space } : {}),
    };
    void navigate({
      to: "/plugins/$pluginId/$",
      params: { pluginId: "wiki", _splat: link.path.replace(/^\/+/, "") },
      search,
    });
  };
}

export function MarkdownWikiLink(props: {
  readonly environmentId?: EnvironmentId | undefined;
  readonly link: WikiLink;
  readonly label: string;
}) {
  const gt = useGT();
  const openWiki = useOpenWikiLink(props.environmentId);
  const locationText =
    props.link.space === "global"
      ? `Wiki · ${props.link.path}`
      : `Wiki · ${props.link.space} / ${props.link.path}`;
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <ContextChip
            kind="mention"
            render={<button type="button" />}
            aria-label={gt("Open Wiki page {label}", { label: props.label })}
            onClick={() => openWiki(props.link)}
          >
            <BookOpenIcon aria-hidden="true" />
            <ContextChipLabel>{props.label}</ContextChipLabel>
          </ContextChip>
        }
      />
      <TooltipPopup>{locationText}</TooltipPopup>
    </Tooltip>
  );
}

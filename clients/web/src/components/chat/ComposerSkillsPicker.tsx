import { useAtomValue } from "@effect/atom-react";
import { useNavigate } from "@tanstack/react-router";
import { T, useGT } from "gt-react";
import { BookOpenIcon, Settings2Icon } from "lucide-react";
import { useEffect, useState } from "react";
import type { EnvironmentId, ScopedThreadRef } from "@t3tools/contracts";

import { useComposerDraftStore, type DraftId } from "../../composerDraftStore";
import { serverEnvironment } from "../../state/server";
import { useThreadSkillsStore } from "../../state/threadSkillsStore";
import { useAtomCommand } from "../../state/use-atom-command";
import { Badge } from "../ui/badge";
import { Button } from "../ui/button";
import { Popover, PopoverPopup, PopoverTrigger } from "../ui/popover";
import { Switch } from "../ui/switch";
import { ComposerControl, ComposerControlIcon } from "./ComposerControl";

const EMPTY_OVERRIDES: Readonly<Record<string, boolean>> = {};

export function ComposerSkillsPicker(props: {
  readonly environmentId: EnvironmentId;
  readonly routeKind: "draft" | "server";
  readonly routeThreadRef: ScopedThreadRef | null;
  readonly draftId: DraftId | null;
  readonly size?: "sm" | "xs";
}) {
  const gt = useGT();
  const navigate = useNavigate();
  const serverConfig = useAtomValue(serverEnvironment.configValueAtom(props.environmentId));
  const skills = serverConfig?.skills;
  const getThreadSkills = useAtomCommand(serverEnvironment.getThreadSkills, {
    reportFailure: false,
  });
  const setThreadSkills = useAtomCommand(serverEnvironment.setThreadSkills, {
    reportFailure: false,
  });

  const draftOverrides = useComposerDraftStore((state) =>
    props.routeKind === "draft" && props.draftId
      ? (state.getDraftSession(props.draftId)?.skillOverrides ?? EMPTY_OVERRIDES)
      : EMPTY_OVERRIDES,
  );
  const setDraftSkillOverrides = useComposerDraftStore((state) => state.setDraftSkillOverrides);

  const threadKey =
    props.routeKind === "server" && props.routeThreadRef
      ? `${props.routeThreadRef.environmentId}:${props.routeThreadRef.threadId}`
      : null;
  const serverOverrides = useThreadSkillsStore((state) =>
    threadKey ? (state.overridesByThreadKey[threadKey] ?? EMPTY_OVERRIDES) : EMPTY_OVERRIDES,
  );
  const loaded = useThreadSkillsStore((state) =>
    threadKey ? Boolean(state.loadedByThreadKey[threadKey]) : true,
  );
  const setStoreOverrides = useThreadSkillsStore((state) => state.setThreadOverrides);
  const clearStoreOverrides = useThreadSkillsStore((state) => state.clearThreadOverrides);
  const [open, setOpen] = useState(false);

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- loads per-thread skill overrides from the server for active threads
  useEffect(() => {
    if (props.routeKind !== "server" || !props.routeThreadRef || !threadKey || !skills || loaded) {
      return;
    }
    let cancelled = false;
    void getThreadSkills({
      environmentId: props.routeThreadRef.environmentId,
      input: { threadId: props.routeThreadRef.threadId },
    }).then((res) => {
      if (cancelled) return;
      if (res._tag === "Success") {
        setStoreOverrides(threadKey, res.value.overrides);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [props.routeKind, props.routeThreadRef, threadKey, skills, loaded, getThreadSkills, setStoreOverrides]);

  if (skills === undefined || skills.length === 0) {
    return null;
  }

  const overrides = props.routeKind === "draft" ? draftOverrides : serverOverrides;
  const activeCount = skills.reduce((count, skill) => {
    const enabled = overrides[skill.id] ?? skill.defaultEnabled;
    return count + (enabled ? 1 : 0);
  }, 0);
  const hasOverrides = Object.keys(overrides).length > 0;
  const size = props.size ?? "sm";

  const handleToggle = (skillId: string, defaultEnabled: boolean, nextEnabled: boolean) => {
    const next: Record<string, boolean> = { ...overrides };
    if (nextEnabled === defaultEnabled) {
      delete next[skillId];
    } else {
      next[skillId] = nextEnabled;
    }
    if (props.routeKind === "draft" && props.draftId) {
      setDraftSkillOverrides(props.draftId, Object.keys(next).length > 0 ? next : null);
      return;
    }
    if (props.routeKind === "server" && props.routeThreadRef && threadKey) {
      setStoreOverrides(threadKey, next);
      void setThreadSkills({
        environmentId: props.routeThreadRef.environmentId,
        input: {
          threadId: props.routeThreadRef.threadId,
          overrides: next,
        },
      }).then((res) => {
        if (res._tag === "Success") {
          setStoreOverrides(threadKey, res.value.overrides);
        }
      });
    }
  };

  const handleReset = () => {
    if (props.routeKind === "draft" && props.draftId) {
      setDraftSkillOverrides(props.draftId, null);
      return;
    }
    if (props.routeKind === "server" && props.routeThreadRef && threadKey) {
      clearStoreOverrides(threadKey);
      void setThreadSkills({
        environmentId: props.routeThreadRef.environmentId,
        input: {
          threadId: props.routeThreadRef.threadId,
          reset: true,
        },
      }).then((res) => {
        if (res._tag === "Success") {
          setStoreOverrides(threadKey, res.value.overrides);
        }
      });
    }
  };

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <ComposerControl
            size={size}
            aria-label={gt("Skills ({count} active)", { count: activeCount })}
            className="shrink-0"
          />
        }
      >
        <ComposerControlIcon icon={BookOpenIcon} size={size} />
        <span data-composer-control-label className="tabular-nums">
          {activeCount > 0 ? `${gt("Skills")} · ${activeCount}` : gt("Skills")}
        </span>
      </PopoverTrigger>
      <PopoverPopup side="top" align="end" width="md" padding="compact">
        <div className="space-y-2">
          <div className="flex items-center justify-between px-1">
            <span className="text-xs font-medium text-muted-foreground">
              <T>Session skills</T>
            </span>
            {hasOverrides ? (
              <button
                type="button"
                className="text-xs text-muted-foreground hover:text-foreground"
                onClick={handleReset}
              >
                <T>Reset to defaults</T>
              </button>
            ) : null}
          </div>
          <div className="max-h-64 space-y-1 overflow-y-auto">
            {skills.map((skill) => {
              const enabled = overrides[skill.id] ?? skill.defaultEnabled;
              const isOverridden = Object.hasOwn(overrides, skill.id);
              return (
                <div
                  key={skill.id}
                  className="flex items-center justify-between gap-3 rounded-lg px-2 py-1.5 hover:bg-muted/50"
                >
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span className="truncate text-sm font-medium text-foreground">
                        {skill.name}
                      </span>
                      {skill.defaultEnabled && !isOverridden ? (
                        <Badge variant="outline">
                          <T>Default</T>
                        </Badge>
                      ) : null}
                    </div>
                    {skill.description ? (
                      <p className="truncate text-xs text-muted-foreground">{skill.description}</p>
                    ) : null}
                  </div>
                  <Switch
                    checked={enabled}
                    aria-label={skill.name}
                    onCheckedChange={(checked) =>
                      handleToggle(skill.id, skill.defaultEnabled, checked)
                    }
                  />
                </div>
              );
            })}
          </div>
          <div className="border-t border-border/50 pt-2">
            <Button
              size="sm"
              variant="ghost"
              className="w-full justify-start"
              onClick={() => {
                setOpen(false);
                void navigate({ to: "/settings/skills" });
              }}
            >
              <Settings2Icon className="size-3.5" />
              <T>Manage skills</T>
            </Button>
          </div>
        </div>
      </PopoverPopup>
    </Popover>
  );
}

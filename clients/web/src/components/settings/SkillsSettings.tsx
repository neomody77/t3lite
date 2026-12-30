import { useAtomValue } from "@effect/atom-react";
import {
  squashAtomCommandFailure,
  type AtomCommandResult,
} from "@t3tools/client-runtime/state/runtime";
import type {
  EnvironmentId,
  LocalSkillCandidate,
  SkillDetail,
  SkillId,
  SkillSourceKind,
  SkillSummary,
} from "@t3tools/contracts";
import { T, useGT } from "gt-react";
import {
  ArrowLeftIcon,
  BookOpenIcon,
  ChevronRightIcon,
  FolderSearchIcon,
  GitBranchIcon,
  HardDriveIcon,
  PenLineIcon,
  PlusIcon,
  RefreshCwIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react";
import { useEffect, useState } from "react";

import { environmentServerConfigsAtom, serverEnvironment } from "../../state/server";
import { useAtomCommand } from "../../state/use-atom-command";
import { Badge } from "../ui/badge";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { Switch } from "../ui/switch";
import { Textarea } from "../ui/textarea";
import { toastManager } from "../ui/toast";
import { SettingsPageContainer, SettingsRow, SettingsSection } from "./settingsLayout";

function failureMessage(result: AtomCommandResult<unknown, unknown>, fallback: string) {
  if (result._tag === "Success") return "";
  const err = squashAtomCommandFailure(result);
  return err instanceof Error && err.message.trim() ? err.message : fallback;
}

function sourceLabel(source: SkillSummary["source"], gt: ReturnType<typeof useGT>) {
  switch (source.kind) {
    case "git":
      return gt("Git");
    case "local":
      return gt("Local");
    default:
      return gt("Manual");
  }
}

function sourceOriginText(source: SkillSummary["source"]): string | null {
  if (source.kind === "git") {
    const parts = [source.url ?? ""];
    if (source.ref) parts.push(`#${source.ref}`);
    if (source.subpath) parts.push(`(${source.subpath})`);
    return parts.filter(Boolean).join(" ");
  }
  if (source.kind === "local") {
    return source.localPath ?? null;
  }
  return null;
}

function SkillListRow(props: {
  readonly environmentId: EnvironmentId;
  readonly skill: SkillSummary;
  readonly onSelect: () => void;
}) {
  const gt = useGT();
  const setDefaultEnabled = useAtomCommand(serverEnvironment.setSkillDefaultEnabled, {
    reportFailure: false,
  });
  const refreshSkill = useAtomCommand(serverEnvironment.refreshSkill, { reportFailure: false });
  const [toggling, setToggling] = useState(false);
  const [refreshing, setRefreshing] = useState(false);

  const handleToggle = async (defaultEnabled: boolean) => {
    setToggling(true);
    const res = await setDefaultEnabled({
      environmentId: props.environmentId,
      input: { skillId: props.skill.id as SkillId, defaultEnabled },
    });
    setToggling(false);
    if (res._tag !== "Success") {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  const handleRefresh = async () => {
    setRefreshing(true);
    const res = await refreshSkill({
      environmentId: props.environmentId,
      input: { skillId: props.skill.id as SkillId },
    });
    setRefreshing(false);
    if (res._tag === "Success") {
      toastManager.add({ type: "success", title: gt("Skill refreshed") });
    } else {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  return (
    <div
      role="button"
      tabIndex={0}
      onClick={props.onSelect}
      onKeyDown={(event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault();
          props.onSelect();
        }
      }}
      className="flex cursor-pointer items-center gap-3 px-3 py-3 text-left transition-colors hover:bg-muted/40 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring sm:px-4"
    >
      <BookOpenIcon className="size-4 shrink-0 text-muted-foreground" />
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-medium text-foreground">{props.skill.name}</span>
          <Badge variant="outline">{sourceLabel(props.skill.source, gt)}</Badge>
          {props.skill.defaultEnabled ? (
            <Badge variant="secondary">
              <T>Default on</T>
            </Badge>
          ) : null}
        </div>
        {props.skill.description ? (
          <p className="mt-0.5 truncate text-xs text-muted-foreground">{props.skill.description}</p>
        ) : (
          <p className="mt-0.5 truncate text-xs text-muted-foreground">{props.skill.id}</p>
        )}
      </div>
      <div
        className="flex shrink-0 items-center gap-2"
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => event.stopPropagation()}
      >
        {props.skill.source.kind === "git" || props.skill.source.kind === "local" ? (
          <Button
            size="icon-xs"
            variant="ghost"
            disabled={refreshing}
            aria-label={gt("Refresh {name}", { name: props.skill.name })}
            onClick={() => void handleRefresh()}
          >
            <RefreshCwIcon className={refreshing ? "size-3.5 animate-spin" : "size-3.5"} />
          </Button>
        ) : null}
        <Switch
          checked={props.skill.defaultEnabled}
          disabled={toggling}
          aria-label={gt("Enable {name} by default", { name: props.skill.name })}
          onCheckedChange={(checked) => void handleToggle(checked)}
        />
      </div>
      <ChevronRightIcon className="size-4 shrink-0 text-muted-foreground" />
    </div>
  );
}

function SkillDetailView(props: {
  readonly environmentId: EnvironmentId;
  readonly environmentLabel: string;
  readonly skill: SkillSummary;
  readonly onBack: () => void;
}) {
  const gt = useGT();
  const getSkill = useAtomCommand(serverEnvironment.getSkill, { reportFailure: false });
  const setDefaultEnabled = useAtomCommand(serverEnvironment.setSkillDefaultEnabled, {
    reportFailure: false,
  });
  const refreshSkill = useAtomCommand(serverEnvironment.refreshSkill, { reportFailure: false });
  const updateContent = useAtomCommand(serverEnvironment.updateSkillContent, {
    reportFailure: false,
  });
  const removeSkill = useAtomCommand(serverEnvironment.removeSkill, { reportFailure: false });

  const [detail, setDetail] = useState<SkillDetail | null>(null);
  const [content, setContent] = useState("");
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [toggling, setToggling] = useState(false);
  const [removing, setRemoving] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);

  const loadDetail = async () => {
    setLoading(true);
    setLoadError(null);
    const res = await getSkill({
      environmentId: props.environmentId,
      input: { skillId: props.skill.id as SkillId },
    });
    setLoading(false);
    if (res._tag === "Success") {
      setDetail(res.value.skill);
      setContent(res.value.skill.content);
    } else {
      setLoadError(failureMessage(res, gt("Operation failed.")));
    }
  };

  // oxlint-disable-next-line t3code/no-unreasoned-state-sync -- fetches skill SKILL.md content from the server when opening or switching skills
  useEffect(() => {
    let cancelled = false;
    void getSkill({
      environmentId: props.environmentId,
      input: { skillId: props.skill.id as SkillId },
    }).then((res) => {
      if (cancelled) return;
      setLoading(false);
      if (res._tag === "Success") {
        setLoadError(null);
        setDetail(res.value.skill);
        setContent(res.value.skill.content);
      } else {
        setLoadError(failureMessage(res, gt("Operation failed.")));
      }
    });
    return () => {
      cancelled = true;
    };
  }, [getSkill, gt, props.environmentId, props.skill.id]);

  const handleToggleDefault = async (defaultEnabled: boolean) => {
    setToggling(true);
    const res = await setDefaultEnabled({
      environmentId: props.environmentId,
      input: { skillId: props.skill.id as SkillId, defaultEnabled },
    });
    setToggling(false);
    if (res._tag !== "Success") {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  const handleRefresh = async () => {
    setRefreshing(true);
    const res = await refreshSkill({
      environmentId: props.environmentId,
      input: { skillId: props.skill.id as SkillId },
    });
    setRefreshing(false);
    if (res._tag === "Success") {
      toastManager.add({ type: "success", title: gt("Skill refreshed from source") });
      await loadDetail();
    } else {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  const handleSave = async () => {
    setSaving(true);
    const res = await updateContent({
      environmentId: props.environmentId,
      input: { skillId: props.skill.id as SkillId, content },
    });
    setSaving(false);
    if (res._tag === "Success") {
      toastManager.add({ type: "success", title: gt("Saved SKILL.md") });
    } else {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  const handleRemove = async () => {
    setRemoving(true);
    const res = await removeSkill({
      environmentId: props.environmentId,
      input: { skillId: props.skill.id as SkillId },
    });
    setRemoving(false);
    if (res._tag === "Success") {
      toastManager.add({ type: "success", title: gt("Skill removed") });
      props.onBack();
    } else {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  const originText = sourceOriginText(props.skill.source);
  const canRefresh = props.skill.source.kind === "git" || props.skill.source.kind === "local";
  const dirty = detail !== null && content !== detail.content;

  return (
    <div className="space-y-6">
      <div className="space-y-4">
        <div>
          <Button size="sm" variant="ghost" onClick={props.onBack}>
            <ArrowLeftIcon className="size-3.5" />
            <T>Skills</T>
          </Button>
        </div>

        <div className="flex flex-wrap items-start justify-between gap-3 rounded-xl border border-border/60 bg-card/40 p-4">
          <div className="flex min-w-0 items-start gap-3">
            <BookOpenIcon className="mt-0.5 size-5 shrink-0 text-muted-foreground" />
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="text-base font-semibold text-foreground">{props.skill.name}</h2>
                <Badge variant="outline">{sourceLabel(props.skill.source, gt)}</Badge>
              </div>
              <p className="mt-1 text-xs text-muted-foreground">
                {props.environmentLabel} · {props.skill.id}
              </p>
              {props.skill.description ? (
                <p className="mt-1.5 text-sm text-muted-foreground">{props.skill.description}</p>
              ) : null}
            </div>
          </div>
          <div className="flex items-center gap-2">
            {canRefresh ? (
              <Button
                size="sm"
                variant="outline"
                disabled={refreshing}
                onClick={() => void handleRefresh()}
              >
                <RefreshCwIcon className={refreshing ? "size-3.5 animate-spin" : "size-3.5"} />
                <T>Refresh</T>
              </Button>
            ) : null}
            <Button
              size="sm"
              variant="outline"
              disabled={removing}
              onClick={() => void handleRemove()}
            >
              <Trash2Icon className="size-3.5" />
              <T>Remove</T>
            </Button>
          </div>
        </div>
      </div>

      <SettingsSection title={gt("Defaults")}>
        <SettingsRow
          title={gt("Enabled by default")}
          description={gt(
            "Automatically enable this skill for sessions unless overridden in the composer.",
          )}
          control={
            <Switch
              checked={props.skill.defaultEnabled}
              disabled={toggling}
              aria-label={gt("Enabled by default")}
              onCheckedChange={(checked) => void handleToggleDefault(checked)}
            />
          }
        />
      </SettingsSection>

      <SettingsSection title={gt("Source")}>
        <SettingsRow
          title={gt("Origin")}
          description={originText ?? gt("Created inside T3Lite")}
        />
        <SettingsRow
          title={gt("Managed copy")}
          description={props.skill.managedPath}
        />
        <SettingsRow
          title={gt("Last updated")}
          description={new Date(props.skill.updatedAt).toLocaleString()}
        />
      </SettingsSection>

      <SettingsSection
        title={gt("SKILL.md")}
        headerAction={
          <Button size="sm" disabled={loading || saving || !dirty} onClick={() => void handleSave()}>
            <T>Save</T>
          </Button>
        }
      >
        <div className="p-3 sm:p-4">
          {loading ? (
            <p className="text-xs text-muted-foreground">
              <T>Loading…</T>
            </p>
          ) : loadError ? (
            <p className="text-xs text-destructive">{loadError}</p>
          ) : (
            <div className="space-y-3">
              <Textarea
                value={content}
                onChange={(event) => setContent(event.target.value)}
                rows={16}
              />
              {detail && detail.files.length > 1 ? (
                <p className="text-xs text-muted-foreground">
                  {gt("Files in managed copy: {files}", { files: detail.files.join(", ") })}
                </p>
              ) : null}
            </div>
          )}
        </div>
      </SettingsSection>
    </div>
  );
}

function InstallSkillPanel(props: {
  readonly environmentId: EnvironmentId;
  readonly onClose: () => void;
  readonly onInstalled: (skillId: string) => void;
}) {
  const gt = useGT();
  const installSkill = useAtomCommand(serverEnvironment.installSkill, { reportFailure: false });
  const [sourceKind, setSourceKind] = useState<SkillSourceKind>("git");
  const [url, setUrl] = useState("");
  const [ref, setRef] = useState("");
  const [subpath, setSubpath] = useState("");
  const [localPath, setLocalPath] = useState("");
  const [id, setId] = useState("");
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [content, setContent] = useState("");
  const [defaultEnabled, setDefaultEnabled] = useState(false);
  const [installing, setInstalling] = useState(false);

  const handleInstall = async () => {
    setInstalling(true);
    const trimmedId = id.trim();
    const res = await installSkill({
      environmentId: props.environmentId,
      input: {
        sourceKind,
        ...(trimmedId ? { id: trimmedId } : {}),
        ...(sourceKind === "git"
          ? {
              url: url.trim(),
              ...(ref.trim() ? { ref: ref.trim() } : {}),
              ...(subpath.trim() ? { subpath: subpath.trim() } : {}),
            }
          : sourceKind === "local"
            ? { localPath: localPath.trim() }
            : {
                ...(name.trim() ? { name: name.trim() } : {}),
                ...(description.trim() ? { description: description.trim() } : {}),
                content,
              }),
        defaultEnabled,
      },
    });
    setInstalling(false);
    if (res._tag === "Success") {
      toastManager.add({
        type: "success",
        title: gt("Installed {name}", { name: res.value.skill.name }),
      });
      props.onInstalled(res.value.skill.id);
    } else {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  return (
    <SettingsSection
      title={gt("Install skill")}
      headerAction={
        <Button size="icon-xs" variant="ghost" aria-label={gt("Close")} onClick={props.onClose}>
          <XIcon className="size-3.5" />
        </Button>
      }
    >
      <div className="space-y-4 p-3 sm:p-4">
        <div className="flex flex-wrap gap-2">
          <Button
            size="sm"
            variant={sourceKind === "git" ? "default" : "outline"}
            onClick={() => setSourceKind("git")}
          >
            <GitBranchIcon className="size-3.5" />
            <T>Git / GitHub</T>
          </Button>
          <Button
            size="sm"
            variant={sourceKind === "local" ? "default" : "outline"}
            onClick={() => setSourceKind("local")}
          >
            <HardDriveIcon className="size-3.5" />
            <T>Local path</T>
          </Button>
          <Button
            size="sm"
            variant={sourceKind === "manual" ? "default" : "outline"}
            onClick={() => setSourceKind("manual")}
          >
            <PenLineIcon className="size-3.5" />
            <T>Create / Paste</T>
          </Button>
        </div>

        {sourceKind === "git" ? (
          <div className="space-y-3">
            <div className="space-y-1">
              <label className="text-xs font-medium text-muted-foreground">
                <T>Git URL or GitHub owner/repo</T>
              </label>
              <Input
                value={url}
                onChange={(event) => setUrl(event.target.value)}
                placeholder={gt(
                  "owner/repo or https://github.com/owner/repo/tree/main/skills/my-skill",
                )}
              />
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1">
                <label className="text-xs font-medium text-muted-foreground">
                  <T>Subpath (optional)</T>
                </label>
                <Input
                  value={subpath}
                  onChange={(event) => setSubpath(event.target.value)}
                  placeholder="skills/my-skill"
                />
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium text-muted-foreground">
                  <T>Branch or tag (optional)</T>
                </label>
                <Input
                  value={ref}
                  onChange={(event) => setRef(event.target.value)}
                  placeholder="main"
                />
              </div>
            </div>
          </div>
        ) : null}

        {sourceKind === "local" ? (
          <div className="space-y-1.5">
            <label className="text-xs font-medium text-muted-foreground">
              <T>Local folder or SKILL.md path</T>
            </label>
            <Input
              value={localPath}
              onChange={(event) => setLocalPath(event.target.value)}
              placeholder="~/.agents/skills/my-skill"
            />
            <p className="text-xs text-muted-foreground">
              <T>
                T3Lite copies the skill into its own managed directory and records this path so you
                can refresh it later.
              </T>
            </p>
          </div>
        ) : null}

        {sourceKind === "manual" ? (
          <div className="space-y-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="space-y-1">
                <label className="text-xs font-medium text-muted-foreground">
                  <T>Name</T>
                </label>
                <Input
                  value={name}
                  onChange={(event) => setName(event.target.value)}
                  placeholder={gt("Release checklist")}
                />
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium text-muted-foreground">
                  <T>Description (optional)</T>
                </label>
                <Input
                  value={description}
                  onChange={(event) => setDescription(event.target.value)}
                  placeholder={gt("Steps to verify before shipping")}
                />
              </div>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium text-muted-foreground">
                <T>SKILL.md</T>
              </label>
              <Textarea
                value={content}
                onChange={(event) => setContent(event.target.value)}
                rows={8}
                placeholder={gt("Write instructions for the agent...")}
              />
            </div>
          </div>
        ) : null}

        <div className="grid gap-3 sm:grid-cols-2">
          <div className="space-y-1">
            <label className="text-xs font-medium text-muted-foreground">
              <T>Custom ID (optional)</T>
            </label>
            <Input
              value={id}
              onChange={(event) => setId(event.target.value)}
              placeholder="my-skill"
            />
          </div>
          <div className="flex items-end justify-between rounded-lg border border-border/50 px-3 py-2">
            <span className="text-sm text-foreground">
              <T>Enabled by default</T>
            </span>
            <Switch checked={defaultEnabled} onCheckedChange={setDefaultEnabled} />
          </div>
        </div>

        <div className="flex justify-end gap-2">
          <Button size="sm" variant="outline" onClick={props.onClose}>
            <T>Cancel</T>
          </Button>
          <Button size="sm" disabled={installing} onClick={() => void handleInstall()}>
            <T>Install</T>
          </Button>
        </div>
      </div>
    </SettingsSection>
  );
}

function EnvironmentSkillsSection(props: {
  readonly environmentId: EnvironmentId;
  readonly environmentLabel: string;
  readonly multipleEnvs: boolean;
  readonly skills: ReadonlyArray<SkillSummary>;
  readonly onSelectSkill: (skillId: string) => void;
}) {
  const gt = useGT();
  const scanLocal = useAtomCommand(serverEnvironment.scanLocalSkills, { reportFailure: false });
  const installSkill = useAtomCommand(serverEnvironment.installSkill, { reportFailure: false });
  const refreshSkill = useAtomCommand(serverEnvironment.refreshSkill, { reportFailure: false });

  const [installOpen, setInstallOpen] = useState(false);
  const [scanning, setScanning] = useState(false);
  const [candidates, setCandidates] = useState<ReadonlyArray<LocalSkillCandidate> | null>(null);
  const [busyPath, setBusyPath] = useState<string | null>(null);

  const handleScan = async () => {
    setScanning(true);
    const res = await scanLocal({ environmentId: props.environmentId, input: {} });
    setScanning(false);
    if (res._tag === "Success") {
      setCandidates(res.value.candidates);
    } else {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  const handleImportCandidate = async (candidate: LocalSkillCandidate) => {
    setBusyPath(candidate.localPath);
    const res = candidate.alreadyInstalled && candidate.installedSkillId
      ? await refreshSkill({
          environmentId: props.environmentId,
          input: { skillId: candidate.installedSkillId as SkillId },
        })
      : await installSkill({
          environmentId: props.environmentId,
          input: {
            sourceKind: "local",
            localPath: candidate.localPath,
            ...(candidate.id ? { id: candidate.id } : {}),
            defaultEnabled: false,
          },
        });
    setBusyPath(null);
    if (res._tag === "Success") {
      toastManager.add({
        type: "success",
        title: candidate.alreadyInstalled
          ? gt("Refreshed {name}", { name: candidate.name })
          : gt("Imported {name}", { name: candidate.name }),
      });
      setCandidates((prev) =>
        prev?.map((item) =>
          item.localPath === candidate.localPath
            ? {
                ...item,
                alreadyInstalled: true,
                installedSkillId: res.value.skill.id,
              }
            : item,
        ) ?? null,
      );
    } else {
      toastManager.add({ type: "error", title: failureMessage(res, gt("Operation failed.")) });
    }
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button size="sm" variant="outline" disabled={scanning} onClick={() => void handleScan()}>
          <FolderSearchIcon className="size-3.5" />
          <T>Scan local</T>
        </Button>
        <Button size="sm" onClick={() => setInstallOpen((open) => !open)}>
          <PlusIcon className="size-3.5" />
          <T>Install skill</T>
        </Button>
      </div>

      {installOpen ? (
        <InstallSkillPanel
          environmentId={props.environmentId}
          onClose={() => setInstallOpen(false)}
          onInstalled={() => setInstallOpen(false)}
        />
      ) : null}

      {candidates !== null ? (
        <SettingsSection
          title={gt("Discovered local skills")}
          headerAction={
            <Button
              size="icon-xs"
              variant="ghost"
              aria-label={gt("Close")}
              onClick={() => setCandidates(null)}
            >
              <XIcon className="size-3.5" />
            </Button>
          }
        >
          {candidates.length === 0 ? (
            <div className="px-4 py-4 text-xs text-muted-foreground">
              <T>
                No local skills found in ~/.agents/skills, ~/.claude/skills, ~/.codex/skills, or
                ~/.cursor/skills.
              </T>
            </div>
          ) : (
            candidates.map((candidate) => (
              <div
                key={candidate.localPath}
                className="flex items-center justify-between gap-3 px-3 py-3 sm:px-4"
              >
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="text-sm font-medium text-foreground">{candidate.name}</span>
                    {candidate.alreadyInstalled ? (
                      <Badge variant="secondary">
                        <T>Imported</T>
                      </Badge>
                    ) : null}
                  </div>
                  <p className="mt-0.5 truncate text-xs text-muted-foreground">
                    {candidate.localPath}
                  </p>
                </div>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={busyPath === candidate.localPath}
                  onClick={() => void handleImportCandidate(candidate)}
                >
                  {candidate.alreadyInstalled ? <T>Refresh</T> : <T>Import</T>}
                </Button>
              </div>
            ))
          )}
        </SettingsSection>
      ) : null}

      <SettingsSection title={props.multipleEnvs ? props.environmentLabel : gt("Installed")}>
        {props.skills.length === 0 ? (
          <div className="px-4 py-6 text-center text-sm text-muted-foreground">
            <T>No skills installed yet. Install one from Git, a local path, or scan your machine.</T>
          </div>
        ) : (
          props.skills.map((skill) => (
            <SkillListRow
              key={skill.id}
              environmentId={props.environmentId}
              skill={skill}
              onSelect={() => props.onSelectSkill(skill.id)}
            />
          ))
        )}
      </SettingsSection>
    </div>
  );
}

export function SkillsSettings(props: {
  readonly selectedSkillId?: string | undefined;
  readonly selectedEnvironmentId?: string | undefined;
  readonly onSelectSkill: (environmentId: EnvironmentId, skillId: string) => void;
  readonly onBackToList: () => void;
}) {
  const gt = useGT();
  const serverConfigs = useAtomValue(environmentServerConfigsAtom);
  const envEntries = [...serverConfigs.entries()].filter(([, config]) => config.skills !== undefined);
  const multipleEnvs = envEntries.length > 1;

  if (props.selectedSkillId) {
    const match = envEntries.find(
      ([envId, config]) =>
        (!props.selectedEnvironmentId || String(envId) === props.selectedEnvironmentId) &&
        (config.skills ?? []).some((skill) => skill.id === props.selectedSkillId),
    );
    const skill = match?.[1].skills?.find((item) => item.id === props.selectedSkillId);
    if (match && skill) {
      return (
        <SettingsPageContainer>
          <SkillDetailView
            environmentId={match[0]}
            environmentLabel={match[1].environment.label}
            skill={skill}
            onBack={props.onBackToList}
          />
        </SettingsPageContainer>
      );
    }
  }

  return (
    <SettingsPageContainer>
      <div className="space-y-1">
        <h1 className="text-lg font-semibold text-foreground">{gt("Skills")}</h1>
        <p className="text-sm text-muted-foreground">
          <T>
            Install reusable SKILL.md instructions into T3Lite. Imported local skills are copied into
            T3Lite&apos;s own directory and can be refreshed anytime from their source.
          </T>
        </p>
      </div>

      {envEntries.length === 0 ? (
        <SettingsSection title={gt("Skills")} hideTitle>
          <div className="px-4 py-6 text-center text-sm text-muted-foreground">
            <T>Connected host does not support managed skills yet.</T>
          </div>
        </SettingsSection>
      ) : (
        envEntries.map(([environmentId, config]) => (
          <EnvironmentSkillsSection
            key={environmentId}
            environmentId={environmentId}
            environmentLabel={config.environment.label}
            multipleEnvs={multipleEnvs}
            skills={config.skills ?? []}
            onSelectSkill={(skillId) => props.onSelectSkill(environmentId, skillId)}
          />
        ))
      )}
    </SettingsPageContainer>
  );
}

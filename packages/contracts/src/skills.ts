import * as Schema from "effect/Schema";
import { ThreadId, TrimmedNonEmptyString } from "./baseSchemas.ts";

export const SkillId = Schema.String.check(Schema.isPattern(/^[a-z0-9][a-z0-9_-]{0,63}$/));
export type SkillId = typeof SkillId.Type;

export const SkillSourceKind = Schema.Literals(["git", "local", "manual"]);
export type SkillSourceKind = typeof SkillSourceKind.Type;

export const SkillSource = Schema.Struct({
  kind: SkillSourceKind,
  url: Schema.optionalKey(Schema.String),
  ref: Schema.optionalKey(Schema.String),
  subpath: Schema.optionalKey(Schema.String),
  localPath: Schema.optionalKey(Schema.String),
});
export type SkillSource = typeof SkillSource.Type;

export const SkillSummary = Schema.Struct({
  id: SkillId,
  name: TrimmedNonEmptyString,
  description: Schema.optionalKey(Schema.String),
  defaultEnabled: Schema.Boolean,
  source: SkillSource,
  managedPath: Schema.String,
  installedAt: Schema.String,
  updatedAt: Schema.String,
  contentHash: Schema.String,
});
export type SkillSummary = typeof SkillSummary.Type;

export const SkillDetail = Schema.Struct({
  id: SkillId,
  name: TrimmedNonEmptyString,
  description: Schema.optionalKey(Schema.String),
  defaultEnabled: Schema.Boolean,
  source: SkillSource,
  managedPath: Schema.String,
  installedAt: Schema.String,
  updatedAt: Schema.String,
  contentHash: Schema.String,
  content: Schema.String,
  files: Schema.Array(Schema.String),
});
export type SkillDetail = typeof SkillDetail.Type;

export const LocalSkillCandidate = Schema.Struct({
  id: Schema.String,
  name: TrimmedNonEmptyString,
  description: Schema.optionalKey(Schema.String),
  localPath: Schema.String,
  sourceRoot: Schema.String,
  alreadyInstalled: Schema.Boolean,
  installedSkillId: Schema.optionalKey(Schema.String),
});
export type LocalSkillCandidate = typeof LocalSkillCandidate.Type;

export class SkillOperationError extends Schema.TaggedError<SkillOperationError>()(
  "SkillOperationError",
  {
    skillId: Schema.optionalKey(Schema.String),
    message: TrimmedNonEmptyString,
  },
) {}

export const SkillsListInput = Schema.Struct({});
export type SkillsListInput = typeof SkillsListInput.Type;

export const SkillsListResult = Schema.Struct({
  skills: Schema.Array(SkillSummary),
  managedDir: Schema.String,
});
export type SkillsListResult = typeof SkillsListResult.Type;

export const SkillsGetInput = Schema.Struct({
  skillId: SkillId,
});
export type SkillsGetInput = typeof SkillsGetInput.Type;

export const SkillsGetResult = Schema.Struct({
  skill: SkillDetail,
});
export type SkillsGetResult = typeof SkillsGetResult.Type;

export const SkillsInstallInput = Schema.Struct({
  sourceKind: SkillSourceKind,
  id: Schema.optionalKey(Schema.String),
  name: Schema.optionalKey(Schema.String),
  description: Schema.optionalKey(Schema.String),
  url: Schema.optionalKey(Schema.String),
  ref: Schema.optionalKey(Schema.String),
  subpath: Schema.optionalKey(Schema.String),
  localPath: Schema.optionalKey(Schema.String),
  content: Schema.optionalKey(Schema.String),
  defaultEnabled: Schema.optionalKey(Schema.Boolean),
  overwrite: Schema.optionalKey(Schema.Boolean),
});
export type SkillsInstallInput = typeof SkillsInstallInput.Type;

export const SkillsInstallResult = Schema.Struct({
  skill: SkillSummary,
  skills: Schema.Array(SkillSummary),
});
export type SkillsInstallResult = typeof SkillsInstallResult.Type;

export const SkillsRefreshInput = Schema.Struct({
  skillId: SkillId,
});
export type SkillsRefreshInput = typeof SkillsRefreshInput.Type;

export const SkillsRefreshResult = Schema.Struct({
  skill: SkillSummary,
  skills: Schema.Array(SkillSummary),
});
export type SkillsRefreshResult = typeof SkillsRefreshResult.Type;

export const SkillsUpdateContentInput = Schema.Struct({
  skillId: SkillId,
  content: Schema.String,
});
export type SkillsUpdateContentInput = typeof SkillsUpdateContentInput.Type;

export const SkillsUpdateContentResult = Schema.Struct({
  skill: SkillSummary,
  skills: Schema.Array(SkillSummary),
});
export type SkillsUpdateContentResult = typeof SkillsUpdateContentResult.Type;

export const SkillsSetDefaultEnabledInput = Schema.Struct({
  skillId: SkillId,
  defaultEnabled: Schema.Boolean,
});
export type SkillsSetDefaultEnabledInput = typeof SkillsSetDefaultEnabledInput.Type;

export const SkillsSetDefaultEnabledResult = Schema.Struct({
  skill: SkillSummary,
  skills: Schema.Array(SkillSummary),
});
export type SkillsSetDefaultEnabledResult = typeof SkillsSetDefaultEnabledResult.Type;

export const SkillsRemoveInput = Schema.Struct({
  skillId: SkillId,
});
export type SkillsRemoveInput = typeof SkillsRemoveInput.Type;

export const SkillsRemoveResult = Schema.Struct({
  skills: Schema.Array(SkillSummary),
});
export type SkillsRemoveResult = typeof SkillsRemoveResult.Type;

export const SkillsScanLocalInput = Schema.Struct({
  roots: Schema.optionalKey(Schema.Array(Schema.String)),
});
export type SkillsScanLocalInput = typeof SkillsScanLocalInput.Type;

export const SkillsScanLocalResult = Schema.Struct({
  candidates: Schema.Array(LocalSkillCandidate),
});
export type SkillsScanLocalResult = typeof SkillsScanLocalResult.Type;

export const SkillsGetThreadInput = Schema.Struct({
  threadId: ThreadId,
});
export type SkillsGetThreadInput = typeof SkillsGetThreadInput.Type;

export const SkillsGetThreadResult = Schema.Struct({
  threadId: ThreadId,
  overrides: Schema.Record(Schema.String, Schema.Boolean),
  enabledSkillIds: Schema.Array(Schema.String),
});
export type SkillsGetThreadResult = typeof SkillsGetThreadResult.Type;

export const SkillsSetThreadInput = Schema.Struct({
  threadId: ThreadId,
  overrides: Schema.optionalKey(Schema.Record(Schema.String, Schema.Boolean)),
  reset: Schema.optionalKey(Schema.Boolean),
});
export type SkillsSetThreadInput = typeof SkillsSetThreadInput.Type;

export const SkillsSetThreadResult = Schema.Struct({
  threadId: ThreadId,
  overrides: Schema.Record(Schema.String, Schema.Boolean),
  enabledSkillIds: Schema.Array(Schema.String),
});
export type SkillsSetThreadResult = typeof SkillsSetThreadResult.Type;

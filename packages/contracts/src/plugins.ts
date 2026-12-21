import * as Schema from "effect/Schema";
import { TrimmedNonEmptyString } from "./baseSchemas.ts";

export const PluginId = Schema.String.check(Schema.isPattern(/^[a-z0-9][a-z0-9_-]{0,63}$/));
export type PluginId = typeof PluginId.Type;

export const PluginSidebarPage = Schema.Struct({
  id: TrimmedNonEmptyString,
  title: TrimmedNonEmptyString,
  icon: Schema.optionalKey(TrimmedNonEmptyString),
  entry: TrimmedNonEmptyString,
  order: Schema.optionalKey(Schema.Number),
});
export type PluginSidebarPage = typeof PluginSidebarPage.Type;

export const PluginSettingFieldType = Schema.Literals(["string", "boolean", "stringList"]);
export type PluginSettingFieldType = typeof PluginSettingFieldType.Type;

export const PluginSettingField = Schema.Struct({
  key: TrimmedNonEmptyString,
  label: TrimmedNonEmptyString,
  description: Schema.optionalKey(TrimmedNonEmptyString),
  type: PluginSettingFieldType,
  default: Schema.optionalKey(Schema.Unknown),
  placeholder: Schema.optionalKey(TrimmedNonEmptyString),
});
export type PluginSettingField = typeof PluginSettingField.Type;

export const PluginRuntimeStatus = Schema.Literals(["stopped", "running", "error", "disabled"]);
export type PluginRuntimeStatus = typeof PluginRuntimeStatus.Type;

export const PluginSummary = Schema.Struct({
  id: PluginId,
  name: TrimmedNonEmptyString,
  version: TrimmedNonEmptyString,
  description: Schema.optionalKey(TrimmedNonEmptyString),
  enabled: Schema.Boolean,
  status: PluginRuntimeStatus,
  error: Schema.optionalKey(TrimmedNonEmptyString),
  hasRuntime: Schema.Boolean,
  hasMcp: Schema.Boolean,
  mcpServerName: Schema.optionalKey(TrimmedNonEmptyString),
  sidebarPages: Schema.Array(PluginSidebarPage),
  settingsSchema: Schema.Array(PluginSettingField),
  config: Schema.Record(Schema.String, Schema.Unknown),
});
export type PluginSummary = typeof PluginSummary.Type;

export const PluginSettingsEntry = Schema.Struct({
  enabled: Schema.optionalKey(Schema.Boolean),
  config: Schema.optionalKey(Schema.Record(Schema.String, Schema.Unknown)),
});
export type PluginSettingsEntry = typeof PluginSettingsEntry.Type;

export class PluginOperationError extends Schema.TaggedError<PluginOperationError>()(
  "PluginOperationError",
  {
    pluginId: Schema.optionalKey(Schema.String),
    message: TrimmedNonEmptyString,
  },
) {}

export const PluginsListInput = Schema.Struct({});
export type PluginsListInput = typeof PluginsListInput.Type;

export const PluginsListResult = Schema.Struct({
  plugins: Schema.Array(PluginSummary),
});
export type PluginsListResult = typeof PluginsListResult.Type;

export const PluginsReloadInput = Schema.Struct({});
export type PluginsReloadInput = typeof PluginsReloadInput.Type;

export const PluginsReloadResult = Schema.Struct({
  plugins: Schema.Array(PluginSummary),
});
export type PluginsReloadResult = typeof PluginsReloadResult.Type;

export const PluginsSetEnabledInput = Schema.Struct({
  pluginId: PluginId,
  enabled: Schema.Boolean,
});
export type PluginsSetEnabledInput = typeof PluginsSetEnabledInput.Type;

export const PluginsSetEnabledResult = Schema.Struct({
  plugin: PluginSummary,
  plugins: Schema.Array(PluginSummary),
});
export type PluginsSetEnabledResult = typeof PluginsSetEnabledResult.Type;

export const PluginsUpdateConfigInput = Schema.Struct({
  pluginId: PluginId,
  config: Schema.Record(Schema.String, Schema.Unknown),
});
export type PluginsUpdateConfigInput = typeof PluginsUpdateConfigInput.Type;

export const PluginsUpdateConfigResult = Schema.Struct({
  plugin: PluginSummary,
  plugins: Schema.Array(PluginSummary),
});
export type PluginsUpdateConfigResult = typeof PluginsUpdateConfigResult.Type;

export const PluginsCallInput = Schema.Struct({
  pluginId: PluginId,
  method: TrimmedNonEmptyString,
  params: Schema.optionalKey(Schema.Unknown),
});
export type PluginsCallInput = typeof PluginsCallInput.Type;

export const PluginsCallResult = Schema.Struct({
  result: Schema.Unknown,
});
export type PluginsCallResult = typeof PluginsCallResult.Type;

export const PluginsReadPageInput = Schema.Struct({
  pluginId: PluginId,
  pageId: TrimmedNonEmptyString,
});
export type PluginsReadPageInput = typeof PluginsReadPageInput.Type;

export const PluginsReadPageResult = Schema.Struct({
  pluginId: PluginId,
  pageId: TrimmedNonEmptyString,
  title: TrimmedNonEmptyString,
  html: Schema.String,
});
export type PluginsReadPageResult = typeof PluginsReadPageResult.Type;

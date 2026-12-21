import { ErrorText } from "../../components/ui/ErrorText";
import { useAtomValue } from "@effect/atom-react";
import { useNavigation, type StaticScreenProps } from "@react-navigation/native";
import { EnvironmentId } from "@t3tools/contracts";
import { providerClients } from "@t3tools/client-runtime/provider-clients";
import { normalizeProviderAccentColor } from "@t3tools/client-runtime/state/provider-instance-display";
import {
  collectLimitAccounts,
  collectLimitPools,
  displayLimitWindows,
  paceRemainingPercent,
  remainingPercent,
  type LimitAccount,
  type LimitPoolWindow,
} from "@t3tools/shared/usageLimits";
import {
  collectExternalUsageLinks,
  collectLimitNotices,
  cursorUsageWindowDetails,
} from "@t3tools/shared/usageLimitsCopy";
import { msg, T, useGT, useMessages, Var } from "gt-react-native";
import { useState } from "react";
import { Pressable, View } from "react-native";
import { useNowMinuteMs } from "../../lib/clock";
import { cn } from "../../lib/cn";
import { tryOpenExternalUrl } from "../../lib/openExternalUrl";
import { ScreenScrollView as ScrollView } from "../../components/ui/ScreenScrollView";
import { useSafeAreaInsets } from "react-native-safe-area-context";

import { SymbolView } from "../../components/ui/AppSymbol";
import { AppText as Text } from "../../components/ui/AppText";
import { ProviderIcon } from "../../components/ProviderIcon";
import type { MessageResolver } from "../../i18n/messages";
import { SettingsScreen } from "../settings/components/SettingsScreen";
import { environmentPresentations } from "../../state/presentation";
import { refillLabel, ResetCredits, resetLabels } from "./UsageLimitsSection";
import { usageProviderKind, useProviderColors } from "./usageProviders";

const PACE_LABEL = {
  ahead: msg("Ahead of pace"),
  on: msg("On pace"),
  under: msg("Under pace"),
} as const;

function accountName(account: LimitAccount, resolve: MessageResolver) {
  if (account.displayName) return account.displayName;
  if (!account.email) return providerClients.get(account.driver)?.label ?? account.driver;
  return (
    emailInitials(account.email) || resolve(msg("Account", { $context: "fallback account name" }))
  );
}

function emailInitials(email: string) {
  const [local = "", domain = ""] = email.split("@");
  return `${local[0] ?? ""}${domain[0] ?? ""}`.toUpperCase();
}

function accountHue(email: string) {
  let hash = 0;
  for (let index = 0; index < email.length; index += 1) {
    hash = (hash * 31 + email.charCodeAt(index)) | 0;
  }
  return Math.abs(hash) % 360;
}

// Same hashed hue as the web account chip, so an account keeps its color across clients.
function AccountChip({ email }: { readonly email: string }) {
  const hue = accountHue(email);
  return (
    <View
      className="size-4 items-center justify-center rounded-full"
      style={{ backgroundColor: `hsl(${hue}, 45%, 82%)` }}
    >
      <Text className="text-[8px] font-t3-bold" style={{ color: `hsl(${hue}, 45%, 28%)` }}>
        {emailInitials(email)}
      </Text>
    </View>
  );
}

function remainingTextClass(remaining: number): string {
  if (remaining <= 10) return "text-red-500";
  if (remaining <= 30) return "text-amber-500";
  return "text-foreground";
}

function LimitProgressBar({
  remaining,
  color,
  timeLeft,
  compact = false,
}: {
  readonly remaining: number;
  readonly color: string;
  readonly timeLeft: number | null;
  readonly compact?: boolean;
}) {
  const [barWidth, setBarWidth] = useState(0);
  const clamped = Math.min(Math.max(remaining, 0), 100);
  const tickX =
    timeLeft === null || barWidth < 8
      ? null
      : Math.min(Math.max((barWidth * timeLeft) / 100, 3), barWidth - 3);
  const bar = (
    <View
      className="h-1.5 flex-row overflow-hidden rounded-full bg-subtle"
      style={barWidth > 0 ? { width: barWidth } : undefined}
    >
      <View
        className={
          clamped <= 10
            ? "h-full rounded-full bg-red-500"
            : clamped <= 30
              ? "h-full rounded-full bg-amber-500"
              : "h-full rounded-full bg-foreground"
        }
        style={[{ flex: clamped }, clamped > 30 ? { backgroundColor: color } : null]}
      />
      <View style={{ flex: 100 - clamped }} />
    </View>
  );
  return (
    <View
      className={compact ? "h-2.5 justify-center" : "h-3 justify-center"}
      onLayout={(event) => setBarWidth(event.nativeEvent.layout.width)}
    >
      {tickX === null ? (
        bar
      ) : (
        <View className="h-1.5">
          {/* Clip the same full-width bar so fill proportions and corner radii stay intact. */}
          {(
            [
              [0, Math.max(0, tickX - 2.5)],
              [Math.min(barWidth, tickX + 2.5), barWidth],
            ] as const
          ).map(([start, end]) => (
            <View
              key={start}
              className="absolute top-0 bottom-0 overflow-hidden"
              style={{ left: start, width: Math.max(0, end - start) }}
            >
              <View style={{ marginLeft: -start }}>{bar}</View>
            </View>
          ))}
        </View>
      )}
      {tickX !== null ? (
        <View
          className="absolute top-px bottom-px w-0.5 rounded-full bg-foreground/80"
          style={{ left: tickX - 1 }}
        />
      ) : null}
    </View>
  );
}

function ResetMeta({
  resetCompact,
  credits,
}: {
  readonly resetCompact: string | undefined;
  readonly credits: number;
}) {
  if (!resetCompact && credits <= 0) return null;
  return (
    <View className="flex-row items-center gap-1.5">
      {resetCompact ? (
        <View className="flex-row items-center gap-1">
          <SymbolView
            name="arrow.clockwise"
            size={11}
            tintColorClassName="accent-foreground-tertiary"
          />
          <Text className="text-xs tabular-nums text-foreground-tertiary">{resetCompact}</Text>
        </View>
      ) : null}
      {credits > 0 ? (
        <View className="flex-row items-center gap-1">
          {resetCompact ? <Text className="text-xs text-foreground-tertiary">·</Text> : null}
          <SymbolView name="ticket" size={11} tintColorClassName="accent-foreground-muted" />
          <Text className="text-xs font-t3-medium tabular-nums text-foreground-muted">
            {credits}
          </Text>
        </View>
      ) : null}
    </View>
  );
}

function PoolWindowRow({
  pool,
  color,
  now,
  environmentIds,
  label,
  description,
  wide,
}: {
  readonly pool: LimitPoolWindow;
  readonly color: string;
  readonly now: number;
  readonly environmentIds: readonly string[] | null;
  readonly label?: string | null;
  readonly description?: string;
  readonly wide: boolean;
}) {
  const navigation = useNavigation();
  const gt = useGT();
  const m = useMessages();
  const nextRefill = pool.resets.find((reset) => reset.restoresPercent > 0);
  const openAccount = (account: LimitAccount) =>
    navigation.navigate("SettingsUsageAccount", {
      accountKey: account.key,
      windowId: pool.id,
      windowKind: pool.kind,
      environmentIds,
    });
  const singleMember =
    pool.columns.length === 1 && pool.columns[0]?.window != null ? pool.columns[0] : null;
  if (singleMember !== null) {
    const { account, window } = singleMember;
    const remaining = remainingPercent(window);
    const timeLeft = paceRemainingPercent(window, now);
    const segmentColor = normalizeProviderAccentColor(account.accentColor) ?? color;
    const reset = resetLabels(window, now, m);
    const resetsIn = reset?.full;
    const credits = account.limits.resetCredits?.availableCount ?? 0;
    const title = label ?? pool.label;
    const accessibilityLabel =
      resetsIn && credits
        ? gt(
            "{window}, {account}, {remaining}% left, {resetsIn}, {credits, plural, other {{credits} reset credits banked}}",
            {
              window: title,
              account: accountName(account, m),
              remaining,
              resetsIn,
              credits,
            },
          )
        : resetsIn
          ? gt("{window}, {account}, {remaining}% left, {resetsIn}", {
              window: title,
              account: accountName(account, m),
              remaining,
              resetsIn,
            })
          : credits
            ? gt(
                "{window}, {account}, {remaining}% left, {credits, plural, other {{credits} reset credits banked}}",
                {
                  window: title,
                  account: accountName(account, m),
                  remaining,
                  credits,
                },
              )
            : gt("{window}, {account}, {remaining}% left", {
                window: title,
                account: accountName(account, m),
                remaining,
              });
    return (
      <Pressable
        accessibilityRole="button"
        accessibilityLabel={accessibilityLabel}
        accessibilityHint={gt("Show account details")}
        onPress={() => openAccount(account)}
        className="gap-2 px-4 py-3 active:opacity-65"
      >
        <View className="flex-row items-baseline justify-between gap-3">
          {label !== null ? (
            <Text numberOfLines={1} className="min-w-0 flex-1 text-sm font-t3-medium text-foreground">
              {title}
            </Text>
          ) : (
            <View className="flex-1" />
          )}
          <Text className="text-xs text-foreground-tertiary">
            <T>
              <Text className={cn("text-sm font-t3-semibold tabular-nums", remainingTextClass(remaining))}>
                <Var>{remaining}</Var>%
              </Text>{" "}
              left
            </T>
          </Text>
        </View>
        {description ? <Text className="text-xs text-foreground-muted">{description}</Text> : null}
        <LimitProgressBar remaining={remaining} color={segmentColor} timeLeft={timeLeft} />
        {pool.pace || reset?.compact || credits > 0 ? (
          <View className="flex-row items-center justify-between gap-3">
            <Text className="text-xs text-foreground-tertiary">
              {pool.pace ? m(PACE_LABEL[pool.pace]) : ""}
            </Text>
            <ResetMeta resetCompact={reset?.compact} credits={credits} />
          </View>
        ) : null}
      </Pressable>
    );
  }
  const summary = (
    <View className="gap-1">
      <View className="flex-row items-baseline justify-between gap-3">
        {label !== null ? (
          <Text numberOfLines={1} className="min-w-0 flex-1 text-sm font-t3-medium text-foreground">
            {label ?? pool.label}
          </Text>
        ) : (
          <View className="flex-1" />
        )}
        <Text className="text-xs text-foreground-tertiary">
          <T>
            <Text
              className={cn(
                "text-sm font-t3-semibold tabular-nums",
                remainingTextClass(pool.remainingPercent),
              )}
            >
              <Var>{pool.remainingPercent}</Var>%
            </Text>{" "}
            left
          </T>
        </Text>
      </View>
      {description ? <Text className="text-xs text-foreground-muted">{description}</Text> : null}
      {pool.pace || nextRefill ? (
        <View className="flex-row items-center justify-between gap-3">
          <Text className="text-xs text-foreground-tertiary">
            {pool.pace ? m(PACE_LABEL[pool.pace]) : ""}
          </Text>
          {nextRefill ? (
            <Text className="text-xs tabular-nums text-foreground-tertiary">
              {refillLabel(nextRefill.member.window, now, nextRefill.restoresPercent, m)}
            </Text>
          ) : null}
        </View>
      ) : null}
    </View>
  );
  const segmentedBar = (
    <View className="flex-row gap-1">
      {pool.columns.map((member, index) => {
        if (!member.window) {
          return <View key={member.account.key} className="h-2.5 min-w-0 flex-1" />;
        }
        const { account, window } = member;
        const remaining = remainingPercent(window);
        const timeLeft = paceRemainingPercent(window, now);
        const segmentColor = normalizeProviderAccentColor(account.accentColor) ?? color;
        return (
          <Pressable
            key={account.key}
            hitSlop={6}
            accessibilityRole="button"
            accessibilityLabel={
              timeLeft === null
                ? gt("Segment {index}, {account}, {remaining}% left", {
                    index: index + 1,
                    account: accountName(account, m),
                    remaining,
                  })
                : gt(
                    "Segment {index}, {account}, {remaining}% left, {timeLeft}% of the window left",
                    {
                      index: index + 1,
                      account: accountName(account, m),
                      remaining,
                      timeLeft,
                    },
                  )
            }
            accessibilityHint={gt("Show account details")}
            onPress={() => openAccount(account)}
            className="min-w-0 flex-1 active:opacity-60"
          >
            <LimitProgressBar
              remaining={remaining}
              color={segmentColor}
              timeLeft={timeLeft}
              compact
            />
          </Pressable>
        );
      })}
    </View>
  );
  const legend = (
    <View className="gap-0.5 pt-0.5">
      {pool.columns.map(({ account, window }, index) => {
        if (!window) return null;
        const segmentColor = normalizeProviderAccentColor(account.accentColor) ?? color;
        const remaining = remainingPercent(window);
        const credits = account.limits.resetCredits?.availableCount ?? 0;
        const reset = resetLabels(window, now, m);
        const resetsIn = reset?.full;
        return (
          <Pressable
            key={account.key}
            accessibilityRole="button"
            accessibilityLabel={
              resetsIn && credits
                ? gt(
                    "Segment {index}, {account}, {remaining}% left, {resetsIn}, {credits, plural, other {{credits} reset credits banked}}",
                    {
                      index: index + 1,
                      account: accountName(account, m),
                      remaining,
                      resetsIn,
                      credits,
                    },
                  )
                : resetsIn
                  ? gt("Segment {index}, {account}, {remaining}% left, {resetsIn}", {
                      index: index + 1,
                      account: accountName(account, m),
                      remaining,
                      resetsIn,
                    })
                  : credits
                    ? gt(
                        "Segment {index}, {account}, {remaining}% left, {credits, plural, other {{credits} reset credits banked}}",
                        {
                          index: index + 1,
                          account: accountName(account, m),
                          remaining,
                          credits,
                        },
                      )
                    : gt("Segment {index}, {account}, {remaining}% left", {
                        index: index + 1,
                        account: accountName(account, m),
                        remaining,
                      })
            }
            accessibilityHint={gt("Show account details")}
            onPress={() => openAccount(account)}
            className="flex-row items-center gap-2 py-1.5 active:opacity-60"
          >
            {account.email ? (
              <AccountChip email={account.email} />
            ) : (
              <View
                className="size-2 shrink-0 rounded-full"
                style={{ backgroundColor: segmentColor }}
              />
            )}
            <Text
              numberOfLines={1}
              className="min-w-0 flex-1 text-xs font-t3-medium text-foreground-muted"
            >
              {accountName(account, m)}
            </Text>
            <Text className="text-xs font-t3-medium tabular-nums text-foreground">
              {remaining}%
            </Text>
            <ResetMeta resetCompact={reset?.compact} credits={credits} />
          </Pressable>
        );
      })}
    </View>
  );
  if (wide) {
    return (
      <View className="flex-row items-start gap-6 px-4 py-3.5">
        <View className="w-48">{summary}</View>
        <View className="min-w-0 flex-1 gap-2">
          {segmentedBar}
          {legend}
        </View>
      </View>
    );
  }
  return (
    <View className="gap-2 px-4 py-3">
      {summary}
      {segmentedBar}
      {legend}
    </View>
  );
}

export function UsageLimitsSection({
  now,
  failedLabels,
  selectedEnvironmentIds,
  wide = false,
}: {
  readonly now: number;
  readonly failedLabels: readonly string[];
  readonly selectedEnvironmentIds: ReadonlySet<EnvironmentId> | null;
  readonly wide?: boolean;
}) {
  const presentations = useAtomValue(environmentPresentations.presentationsWithProvidersAtom);
  const selected =
    selectedEnvironmentIds === null
      ? presentations
      : new Map([...presentations].filter(([id]) => selectedEnvironmentIds.has(id)));
  const pools = collectLimitPools(collectLimitAccounts(selected), now);
  const m = useMessages();
  const notices = collectLimitNotices(selected, m);
  const externalLinks = collectExternalUsageLinks(selected, m);
  const colors = useProviderColors();
  const gt = useGT();
  return (
    <View className="gap-5">
      {pools.length === 0 &&
      notices.length === 0 &&
      failedLabels.length === 0 &&
      externalLinks.length === 0 ? (
        <Text className="py-12 text-center text-base text-foreground-muted">
          {selected.size === 0
            ? gt("Select an environment to see limits.")
            : gt("No provider on the selected environments reports subscription limits.")}
        </Text>
      ) : null}
      {pools.map((pool) => {
        const windows = displayLimitWindows(pool);
        const providerName = providerClients.get(pool.driver)?.label ?? pool.driver;
        const singleAccount = pool.accounts.length === 1 ? pool.accounts[0] : null;
        const singleAccountName =
          singleAccount && singleAccount.displayName && singleAccount.displayName !== providerName
            ? singleAccount.displayName
            : null;
        return (
          <View key={pool.driver} className="gap-2">
            <View className="flex-row items-center gap-1.5 px-1">
              <ProviderIcon provider={pool.driver} size={15} />
              <Text className="text-xs font-t3-semibold text-foreground-muted">{providerName}</Text>
              {singleAccountName ? (
                <Text numberOfLines={1} className="shrink text-xs text-foreground-tertiary">
                  · {singleAccountName}
                </Text>
              ) : null}
            </View>
            <View className="overflow-hidden rounded-2xl border border-border-subtle bg-grouped-card">
              {windows.map((window, index) => {
                const details =
                  pool.driver === "cursor"
                    ? cursorUsageWindowDetails(window.id, pool, m)
                    : undefined;
                return (
                  <View key={`${window.kind}:${window.id}`}>
                    {index > 0 ? <View className="mx-4 border-t border-border-subtle" /> : null}
                    <PoolWindowRow
                      pool={window}
                      color={colors[usageProviderKind(pool.driver) ?? "codex"]}
                      now={now}
                      environmentIds={
                        selectedEnvironmentIds === null ? null : [...selectedEnvironmentIds]
                      }
                      label={details?.label}
                      description={details?.description}
                      wide={wide}
                    />
                  </View>
                );
              })}
            </View>
          </View>
        );
      })}
      {externalLinks.map((link) => (
        <View
          key={link.url}
          className="gap-3 rounded-2xl border border-border-subtle bg-grouped-card p-4"
        >
          <Text className="text-base font-t3-medium text-foreground">{link.label}</Text>
          <Text className="text-xs text-foreground-muted">{link.accounts.join(", ")}</Text>
          {link.message ? (
            <Text className="text-sm text-foreground-muted">{link.message}</Text>
          ) : null}
          <Pressable
            accessibilityRole="link"
            className="min-h-11 justify-center"
            onPress={() => void tryOpenExternalUrl(link.url)}
          >
            <Text className="text-sm font-t3-medium text-primary">
              <T>Manage usage</T>
            </Text>
          </Pressable>
        </View>
      ))}
      {notices.length > 0 || failedLabels.length > 0 ? (
        <View
          accessible
          accessibilityRole="alert"
          accessibilityLiveRegion="polite"
          className="flex-row items-start gap-2 rounded-xl border border-warning-border bg-warning px-3.5 py-3"
        >
          <SymbolView
            name="exclamationmark.triangle"
            size={16}
            tintColorClassName="accent-warning-foreground"
          />
          <View className="min-w-0 flex-1 gap-0.5">
            {notices.map((notice) => (
              <Text key={notice} className="text-sm font-t3-medium text-warning-foreground">
                {notice}
              </Text>
            ))}
            {failedLabels.length > 0 ? (
              <ErrorText className="text-sm font-t3-medium text-warning-foreground">
                {gt("{environments} could not refresh limits. Showing the last known values.", {
                  environments: failedLabels.join(", "),
                })}
              </ErrorText>
            ) : null}
          </View>
        </View>
      ) : null}
    </View>
  );
}

type AccountScreenProps = StaticScreenProps<{
  accountKey: string;
  windowId: string;
  windowKind: LimitPoolWindow["kind"];
  environmentIds: readonly string[] | null;
}>;

export function UsageLimitAccountScreen({ route }: AccountScreenProps) {
  const insets = useSafeAreaInsets();
  const presentations = useAtomValue(environmentPresentations.presentationsWithProvidersAtom);
  const { accountKey, windowId, windowKind, environmentIds } = route.params;
  const now = useNowMinuteMs();
  const selectedIds =
    environmentIds === null ? null : new Set(environmentIds.map((id) => EnvironmentId.make(id)));
  const selected =
    selectedIds === null
      ? presentations
      : new Map([...presentations].filter(([id]) => selectedIds.has(id)));
  const accounts = collectLimitAccounts(selected);
  const account = accounts.find((candidate) => candidate.key === accountKey);
  const pool = collectLimitPools(accounts, now)
    .find((candidate) => candidate.driver === account?.driver)
    ?.windows.find((candidate) => candidate.id === windowId && candidate.kind === windowKind);
  const window = pool?.members.find((member) => member.account.key === accountKey)?.window;
  const evenPace = window ? paceRemainingPercent(window, now) : null;
  const reset = pool?.resets.find((candidate) => candidate.member.account.key === accountKey);
  const [revealed, setRevealed] = useState(false);
  const gt = useGT();
  return (
    <SettingsScreen title={gt("Account", { $context: "screen title" })}>
      <ScrollView
        contentInsetAdjustmentBehavior="automatic"
        contentContainerClassName="gap-5 p-5"
        contentContainerStyle={{ paddingBottom: insets.bottom + 24 }}
      >
        {!account || !window ? (
          <Text className="text-base text-foreground-muted">
            <T>This account is no longer reporting limits on the selected environments.</T>
          </Text>
        ) : (
          <>
            <View className="gap-2">
              <View className="flex-row items-center gap-2">
                <ProviderIcon provider={account.driver} size={24} />
                <Text className="flex-1 text-xl font-t3-bold text-foreground">
                  {account.displayName ??
                    providerClients.get(account.driver)?.label ??
                    account.driver}
                </Text>
              </View>
              {account.email ? (
                <Pressable
                  accessibilityRole="button"
                  accessibilityLabel={
                    revealed ? gt("Hide account email") : gt("Reveal account email")
                  }
                  onPress={() => setRevealed((value) => !value)}
                  className="min-h-[44px] justify-center"
                >
                  <Text className="text-sm text-foreground-muted">
                    {revealed ? account.email : "••••••@••••••"}
                  </Text>
                </Pressable>
              ) : null}
              {account.plan ? (
                <Text selectable className="text-sm text-foreground-muted">
                  {account.plan}
                </Text>
              ) : null}
            </View>
            <View className="gap-3 rounded-2xl border border-border-subtle bg-grouped-card p-4">
              <Text className="text-sm font-t3-medium text-foreground">{window.label}</Text>
              <Text className="text-3xl font-t3-bold tabular-nums text-foreground">
                <T>
                  <Var>{remainingPercent(window)}</Var>% left
                </T>
              </Text>
              {window.resetsAt ? (
                <Text selectable className="text-sm text-foreground-muted">
                  <T>
                    Resets{" "}
                    <Var>
                      {new Date(window.resetsAt).toLocaleString(undefined, {
                        dateStyle: "medium",
                        timeStyle: "short",
                      })}
                    </Var>
                  </T>
                </Text>
              ) : null}
              {evenPace !== null ? (
                <Text className="text-sm text-foreground-muted">
                  <T>
                    Even pace: <Var>{evenPace}</Var>% left by now
                  </T>
                </Text>
              ) : null}
              {reset && reset.restoresPercent > 0 ? (
                <Text className="text-sm text-foreground-muted">
                  <T>
                    Restores <Var>{reset.restoresPercent}</Var>% of the pool
                  </T>
                </Text>
              ) : null}
            </View>
            <View className="gap-2 rounded-2xl border border-border-subtle bg-grouped-card p-4">
              <Text className="text-sm font-t3-medium text-foreground">
                {account.environments.length
                  ? gt("Signed in", {
                      $context: "heading for environments signed in to the account",
                    })
                  : gt("Source", { $context: "heading for where account limits come from" })}
              </Text>
              {account.environments.length ? (
                account.environments.map((environment) => (
                  <Text key={environment.environmentId} className="text-sm text-foreground-muted">
                    {environment.label}
                  </Text>
                ))
              ) : (
                <Text className="text-sm text-foreground-muted">{account.sourceLabel}</Text>
              )}
            </View>
            {account.redeem && account.limits.resetCredits ? (
              <View className="gap-3 rounded-2xl border border-border-subtle bg-grouped-card p-4">
                <Text className="text-sm font-t3-medium text-foreground">
                  <T>Reset credits</T>
                </Text>
                <ResetCredits
                  key={account.key}
                  environmentId={account.redeem.environmentId}
                  input={account.redeem.input}
                  credits={account.limits.resetCredits}
                  now={now}
                />
              </View>
            ) : null}
          </>
        )}
      </ScrollView>
    </SettingsScreen>
  );
}

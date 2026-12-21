import {
  type AuthClientPresentationMetadata,
  type DesktopSshEnvironmentBootstrap,
  type DesktopSshEnvironmentTarget,
  EnvironmentId,
} from "@t3tools/contracts";
import * as Context from "effect/Context";
import * as Effect from "effect/Effect";
import * as Stream from "effect/Stream";
import type * as Option from "effect/Option";

import { ConnectionBlockedError, type ConnectionAttemptError } from "../connection/model.ts";
import { msg } from "gt-i18n";
import { translatableDetail } from "../errors/translatable.ts";

export type ConnectionActivityStatus = "active" | "suspended";

export class ConnectionActivity extends Context.Reference<{
  readonly status: Effect.Effect<ConnectionActivityStatus>;
  /** Emits the current state on subscription, then subsequent changes. */
  readonly changes: Stream.Stream<ConnectionActivityStatus>;
}>("@t3tools/client-runtime/platform/capabilities/ConnectionActivity", {
  defaultValue: () => ({ status: Effect.succeed("active"), changes: Stream.make("active") }),
}) {}

export interface TailcatTransport {
  readonly httpBaseUrl: string;
  readonly close: Effect.Effect<void>;
}

export class TailcatGateway extends Context.Reference<{
  readonly open: (input: {
    readonly connectionId: string;
    readonly remotePort: number;
    readonly address?: string;
  }) => Effect.Effect<TailcatTransport, ConnectionAttemptError>;
  readonly saveAddress: (
    connectionId: string,
    address: string,
  ) => Effect.Effect<void, ConnectionAttemptError>;
  readonly removeAddress: (connectionId: string) => Effect.Effect<void>;
  /** Returns a non-secret display hint (such as DERP host or region), never the raw address. */
  readonly describeAddress?: (address: string) => Effect.Effect<string | null | undefined>;
}>("@t3tools/client-runtime/platform/capabilities/TailcatGateway", {
  defaultValue: () => ({
    open: () =>
      Effect.fail(
        new ConnectionBlockedError({
          reason: "unsupported",
          ...translatableDetail(
            msg(
              "Tailcat is unavailable in this app build. Install a build with the Tailcat native module.",
            ),
          ),
        }),
      ),
    saveAddress: () => Effect.void,
    removeAddress: () => Effect.void,
  }),
}) {}

export interface PreparedSshEnvironment {
  readonly bootstrap: DesktopSshEnvironmentBootstrap;
  readonly bearerToken: string;
}

export interface ProvisionedSshEnvironment extends PreparedSshEnvironment {
  readonly environmentId: EnvironmentId;
  readonly label: string;
}

/** Stable for one signed-in session, including same-account token refreshes. */
export interface CloudSessionIdentity {
  readonly accountId: string;
}

export class CloudSession extends Context.Service<
  CloudSession,
  {
    readonly identity: Effect.Effect<Option.Option<CloudSessionIdentity>>;
    readonly clerkToken: Effect.Effect<string, ConnectionAttemptError>;
  }
>()("@t3tools/client-runtime/platform/capabilities/CloudSession") {}

export class RelayDeviceIdentity extends Context.Service<
  RelayDeviceIdentity,
  {
    readonly deviceId: Effect.Effect<Option.Option<string>, ConnectionAttemptError>;
  }
>()("@t3tools/client-runtime/platform/capabilities/RelayDeviceIdentity") {}

/**
 * A random id this client keeps across launches. Environments it connects to
 * record its hash, so two environments opened from one device share an owner
 * in analytics even when nobody is signed in.
 */
export class AnalyticsDevice extends Context.Reference<{
  readonly id: Effect.Effect<Option.Option<string>>;
}>("@t3tools/client-runtime/platform/capabilities/AnalyticsDevice", {
  defaultValue: () => ({ id: Effect.succeedNone }),
}) {}

export class ClientPresentation extends Context.Service<
  ClientPresentation,
  {
    readonly metadata: AuthClientPresentationMetadata;
  }
>()("@t3tools/client-runtime/platform/capabilities/ClientPresentation") {}

export class PrimaryEnvironmentAuth extends Context.Service<
  PrimaryEnvironmentAuth,
  {
    readonly bearerToken: Effect.Effect<Option.Option<string>, ConnectionAttemptError>;
  }
>()("@t3tools/client-runtime/platform/capabilities/PrimaryEnvironmentAuth") {}

export class SshEnvironmentGateway extends Context.Service<
  SshEnvironmentGateway,
  {
    /**
     * With `expectedEnvironmentId`, a server that is a different machine fails
     * before its one-time pairing credential is spent.
     */
    readonly provision: (
      target: DesktopSshEnvironmentTarget,
      expectedEnvironmentId?: EnvironmentId,
    ) => Effect.Effect<ProvisionedSshEnvironment, ConnectionAttemptError>;
    /**
     * Starts or reuses the remote server for a saved connection. Returns
     * `bearerToken`, the token this client saved from an earlier pairing, while
     * the host still accepts it with the standard scopes, and pairs again only
     * when it does not, so a reconnect adds no session on the host.
     */
    readonly prepare: (input: {
      readonly connectionId: string;
      readonly expectedEnvironmentId: EnvironmentId;
      readonly target: DesktopSshEnvironmentTarget;
      readonly bearerToken?: string;
    }) => Effect.Effect<PreparedSshEnvironment, ConnectionAttemptError>;
    readonly disconnect: (
      target: DesktopSshEnvironmentTarget,
    ) => Effect.Effect<void, ConnectionAttemptError>;
  }
>()("@t3tools/client-runtime/platform/capabilities/SshEnvironmentGateway") {}

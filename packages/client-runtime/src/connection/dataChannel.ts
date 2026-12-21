// Local RequestInit metadata, never a request header. Only primary cookie reads carry it.
export const primaryReadEnvironment = Symbol("primaryReadEnvironment");
export interface EnvironmentRequestInit extends RequestInit {
  [primaryReadEnvironment]?: string;
}

// A channel belongs to an existing authenticated connection, not a new connection pool.
export interface ChannelRequest {
  method: "GET" | "POST";
  path: string;
  headers: Record<string, string>;
  body?: Blob;
  signal: AbortSignal;
  onProgress?: (fraction: number) => void;
}

export interface RequestChannel {
  request(input: ChannelRequest): Promise<Response>;
}

export interface PreferredChannel extends RequestChannel {
  isReady(): boolean;
  waitReady(timeoutMs: number, signal: AbortSignal): Promise<boolean>;
}

export interface ChannelLease {
  lifetime: AbortSignal;
  preferred: PreferredChannel;
  fallback: RequestChannel;
  accepts(input: ChannelRequest): boolean;
  waitMs(input: ChannelRequest): number;
}

/** Select once before dispatch. A rejected or ambiguous write must never trigger failover. */
export function createDataChannel(defaultChannel: RequestChannel) {
  const leases = new Map<string, ChannelLease>();
  return {
    attach(environmentId: string, lease: ChannelLease) {
      lease.lifetime.throwIfAborted();
      if (leases.has(environmentId)) throw new Error("Data channel already attached");
      leases.set(environmentId, lease);
      lease.lifetime.addEventListener("abort", () => leases.delete(environmentId), { once: true });
    },
    // Interactive reads never wait for promotion. Undefined means no dispatch occurred.
    tryRead(environmentId: string, input: ChannelRequest): Promise<Response> | undefined {
      const lease = leases.get(environmentId);
      if (
        input.method !== "GET" ||
        input.body ||
        !lease?.accepts(input) ||
        !lease.preferred.isReady()
      )
        return;
      input.signal.throwIfAborted();
      lease.lifetime.throwIfAborted();
      return lease.preferred.request(input);
    },
    async request(environmentId: string, input: ChannelRequest, onDispatch?: () => void) {
      input.signal.throwIfAborted();
      const lease = leases.get(environmentId);
      if (!lease?.accepts(input)) {
        onDispatch?.();
        return { response: await defaultChannel.request(input), route: "default" as const };
      }
      const { preferred, lifetime } = lease;
      const wait = lease.waitMs(input);
      if (!preferred.isReady() && wait > 0) {
        await preferred.waitReady(wait, input.signal);
      }
      lifetime.throwIfAborted();
      input.signal.throwIfAborted();
      const route = preferred.isReady() ? "preferred" : "fallback";
      const channel = lease[route];
      onDispatch?.();
      return { response: await channel.request(input), route };
    },
  };
}

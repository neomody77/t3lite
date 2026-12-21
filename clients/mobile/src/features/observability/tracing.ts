import * as Layer from "effect/Layer";
import * as Option from "effect/Option";
import { RelayClientTracer } from "@t3tools/shared/relayTracing";

export interface TracingConfig {
  readonly tracesUrl: string;
  readonly tracesDataset: string;
  readonly tracesToken: string;
}

export interface TracingResource {
  readonly serviceVersion?: string;
  readonly serviceInstanceId: string;
  readonly appVariant: string;
}

export function resolveTracingConfig(): TracingConfig | null {
  return null;
}

// Ignore persisted and build-time upstream configuration: no exporter may be installed.
export function layerFromConfig(_config: TracingConfig | null, _resource: TracingResource) {
  return Layer.succeed(RelayClientTracer, Option.none());
}

export const layer = Layer.succeed(RelayClientTracer, Option.none());

import * as ClientTracer from "./clientTracer";

// This fork keeps client diagnostics local, including when built with upstream export settings.
export async function configureClientTracing(): Promise<void> {
  ClientTracer.setDelegate(null);
}

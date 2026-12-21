import { requireOptionalNativeModule } from "expo";

export type TailcatConnection = { handle: string; httpBaseUrl: string };
export type TailcatPath = { kind: "direct" | "relay" | "unknown"; latencyMs?: number };

export type BackgroundConnectionState = {
  readonly enabled: boolean;
  readonly running: boolean;
  readonly starting: boolean;
  readonly appVisible: boolean;
  readonly taskToken: string | null;
  readonly errorCode: string | null;
};

export type T3TailcatModule = {
  createIdentity(): Promise<string>;
  open(address: string, remotePort: number, identity: string): Promise<TailcatConnection>;
  close(handle: string): Promise<void>;
  path(handle: string): Promise<TailcatPath>;
  getBackgroundConnectionState?(): Promise<BackgroundConnectionState>;
  configureBackgroundConnection?(
    title: string,
    body: string,
    stop: string,
    channel: string,
  ): Promise<void>;
  setBackgroundConnectionEnabled?(enabled: boolean): Promise<BackgroundConnectionState>;
  isHandleOpen?(handle: string): boolean;
  addListener?: {
    (
      event: "onBackgroundConnectionState",
      listener: (state: BackgroundConnectionState) => void,
    ): { remove(): void };
    (
      event: "onHandlesClosed",
      listener: (event: { readonly handles: readonly string[] }) => void,
    ): { remove(): void };
  };
};

// Callers report native availability when the user selects this transport.
export default requireOptionalNativeModule<T3TailcatModule>("T3Tailcat");

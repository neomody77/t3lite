export interface NativeMacTailcatOpenResult {
  readonly handle: string;
  readonly httpBaseUrl: string;
}

export interface NativeMacTailcatPathResult {
  readonly kind: "direct" | "relay" | "unknown";
  readonly latencyMs?: number;
}

export interface NativeMacTailcatBridge {
  readonly createIdentity: () => Promise<string>;
  readonly open: (
    address: string,
    remotePort: number,
    identity: string,
  ) => Promise<NativeMacTailcatOpenResult>;
  readonly close: (handle: string) => Promise<boolean>;
  readonly path: (handle: string) => Promise<NativeMacTailcatPathResult>;
  readonly describeAddress: (address: string) => Promise<string | null>;
  readonly isHandleOpen: (handle: string) => Promise<boolean>;
  readonly onHandlesClosed: (listener: (handles: ReadonlyArray<string>) => void) => () => void;
}

export interface NativeMacSecretsBridge {
  readonly getItem: (key: string) => Promise<string | null>;
  readonly setItem: (key: string, value: string) => Promise<void>;
  readonly removeItem: (key: string) => Promise<void>;
}

export interface NativeMacShellBridge {
  readonly openExternal: (url: string) => Promise<boolean>;
  readonly pickFolder: (options?: {
    readonly defaultPath?: string;
    readonly title?: string;
  }) => Promise<string | null>;
  readonly onOpenUrl: (listener: (url: string) => void) => () => void;
  readonly isFullscreen: () => boolean;
  readonly onFullscreenChange: (listener: (fullscreen: boolean) => void) => () => void;
  readonly startWindowDrag: () => void;
  readonly toggleMaximize: () => void;
}

export interface NativeMacBridge {
  readonly platform: "darwin";
  readonly tailcat: NativeMacTailcatBridge;
  readonly secrets: NativeMacSecretsBridge;
  readonly shell: NativeMacShellBridge;
}

declare global {
  interface Window {
    __t3NativeMac?: NativeMacBridge;
  }
}

export function getNativeMacBridge(): NativeMacBridge | undefined {
  if (typeof window === "undefined") return undefined;
  return window.__t3NativeMac;
}

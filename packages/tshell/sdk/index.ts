export type TShellPermission =
  | "tailcat"
  | "secrets"
  | "shell.openExternal"
  | "shell.pickFolder"
  | "shell.openUrl"
  | "shell.window";

export interface TailcatAppInfo {
  readonly id: string;
  readonly name: string;
  readonly permissions: ReadonlyArray<TShellPermission>;
}

export interface TailcatOpenResult {
  readonly handle: string;
  readonly httpBaseUrl: string;
}

export interface TailcatPathResult {
  readonly kind: "direct" | "relay" | "unknown";
  readonly latencyMs?: number;
}

export interface TShellBridge {
  readonly version: 1;
  readonly platform: "darwin";
  readonly app: TailcatAppInfo;
  readonly hasPermission: (permission: TShellPermission) => boolean;
  readonly tailcat: {
    readonly createIdentity: () => Promise<string>;
    readonly open: (
      address: string,
      remotePort: number,
      identity: string,
    ) => Promise<TailcatOpenResult>;
    readonly close: (handle: string) => Promise<boolean>;
    readonly closeAll: () => Promise<boolean>;
    readonly path: (handle: string) => Promise<TailcatPathResult>;
    readonly describeAddress: (address: string) => Promise<string | null>;
    readonly isHandleOpen: (handle: string) => Promise<boolean>;
    readonly onHandlesClosed: (listener: (handles: ReadonlyArray<string>) => void) => () => void;
  };
  readonly secrets: {
    readonly getItem: (key: string) => Promise<string | null>;
    readonly setItem: (key: string, value: string) => Promise<void>;
    readonly removeItem: (key: string) => Promise<void>;
  };
  readonly shell: {
    readonly openExternal: (url: string) => Promise<boolean>;
    readonly pickFolder: (options?: {
      readonly defaultPath?: string;
      readonly title?: string;
    }) => Promise<string | null>;
    readonly download?: (options: {
      readonly url: string;
      readonly filename?: string;
    }) => Promise<{
      readonly path: string;
      readonly filename: string;
      readonly totalBytes: number;
      readonly queued: boolean;
    }>;
    readonly openLauncher: () => Promise<boolean>;
    readonly onOpenUrl: (listener: (url: string) => void) => () => void;
    readonly isFullscreen: () => boolean;
    readonly onFullscreenChange: (listener: (fullscreen: boolean) => void) => () => void;
    readonly startWindowDrag: () => void;
    readonly toggleMaximize: () => void;
  };
}

export interface TShellAppManifest {
  readonly id: string;
  readonly name: string;
  readonly description?: string;
  readonly icon?: string;
  readonly accent?: string;
  readonly entryType: "url" | "tailcat";
  readonly url?: string;
  readonly tailcat?: {
    readonly address: string;
    readonly remotePort: number;
    readonly path?: string;
  };
  readonly schemes?: ReadonlyArray<string>;
  readonly permissions: ReadonlyArray<TShellPermission>;
  readonly width?: number;
  readonly height?: number;
}

declare global {
  interface Window {
    __tshell?: TShellBridge;
  }
}

export function getTShell(): TShellBridge | undefined {
  if (typeof window === "undefined") return undefined;
  return window.__tshell;
}

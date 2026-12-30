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

export type NativeMacWebUpdateStatus =
  | "idle"
  | "checking"
  | "up-to-date"
  | "available"
  | "downloading"
  | "ready"
  | "incompatible"
  | "error";

export interface NativeMacWebBundleInfo {
  readonly source: "bundled" | "ota";
  readonly id?: string;
  readonly bundleHash: string;
  readonly version?: string;
  readonly commit?: string;
  readonly createdAt?: string;
}

export interface NativeMacWebUpdateReleaseInfo {
  readonly id: string;
  readonly bundleHash: string;
  readonly version: string;
  readonly commit?: string;
  readonly createdAt: string;
  readonly totalBytes: number;
  readonly fileCount: number;
}

export interface NativeMacWebUpdateProgress {
  readonly downloadedFiles: number;
  readonly totalFiles: number;
  readonly reusedFiles: number;
  readonly downloadedBytes: number;
  readonly totalBytes: number;
}

export interface NativeMacWebUpdateState {
  readonly enabled: boolean;
  readonly status: NativeMacWebUpdateStatus;
  readonly bridgeVersion: number;
  readonly current?: NativeMacWebBundleInfo;
  readonly available?: NativeMacWebUpdateReleaseInfo;
  readonly pending?: NativeMacWebUpdateReleaseInfo;
  readonly progress?: NativeMacWebUpdateProgress;
  readonly checkedAt?: string;
  readonly error?: string;
}

export interface NativeMacWebUpdateBridge {
  readonly getState: () => Promise<NativeMacWebUpdateState>;
  readonly check: (options?: {
    readonly autoDownload?: boolean;
    readonly quiet?: boolean;
  }) => Promise<NativeMacWebUpdateState>;
  readonly download: () => Promise<NativeMacWebUpdateState>;
  readonly apply: () => Promise<NativeMacWebUpdateState>;
  readonly resetToBundled: () => Promise<NativeMacWebUpdateState>;
  readonly onStateChange: (listener: (state: NativeMacWebUpdateState) => void) => () => void;
  readonly onCheckRequested: (listener: () => void) => () => void;
}

export interface NativeMacBridge {
  readonly platform: "darwin";
  readonly tailcat: NativeMacTailcatBridge;
  readonly secrets: NativeMacSecretsBridge;
  readonly shell: NativeMacShellBridge;
  readonly webUpdate?: NativeMacWebUpdateBridge;
}

declare global {
  interface Window {
    __t3NativeMac?: NativeMacBridge;
    __tshell?: NativeMacBridge;
  }
}

export function getNativeMacBridge(): NativeMacBridge | undefined {
  if (typeof window === "undefined") return undefined;
  return window.__t3NativeMac ?? window.__tshell;
}

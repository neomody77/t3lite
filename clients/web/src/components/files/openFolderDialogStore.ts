import type { EnvironmentId, ScopedThreadRef } from "@t3tools/contracts";
import { create } from "zustand";

export interface OpenFolderDialogRequest {
  readonly threadRef: ScopedThreadRef;
  readonly environmentId: EnvironmentId;
  readonly mode: "open" | "switch";
  readonly surfaceId?: string;
  readonly initialPath?: string;
  readonly workspaceRoot?: string | null;
}

interface OpenFolderDialogState {
  request: OpenFolderDialogRequest | null;
  open: (request: OpenFolderDialogRequest) => void;
  close: () => void;
}

export const useOpenFolderDialogStore = create<OpenFolderDialogState>((set) => ({
  request: null,
  open: (request) => set({ request }),
  close: () => set({ request: null }),
}));

export function openFolderDialog(request: OpenFolderDialogRequest): void {
  useOpenFolderDialogStore.getState().open(request);
}

const RECENT_FOLDERS_KEY = "t3lite:recent-sidebar-folders";
const MAX_RECENT_FOLDERS = 6;

export function readRecentSidebarFolders(): string[] {
  try {
    const raw = localStorage.getItem(RECENT_FOLDERS_KEY);
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter((item): item is string => typeof item === "string" && item.trim().length > 0)
      .slice(0, MAX_RECENT_FOLDERS);
  } catch {
    return [];
  }
}

export function recordRecentSidebarFolder(path: string): void {
  const trimmed = path.trim();
  if (!trimmed) return;
  try {
    const next = [trimmed, ...readRecentSidebarFolders().filter((entry) => entry !== trimmed)].slice(
      0,
      MAX_RECENT_FOLDERS,
    );
    localStorage.setItem(RECENT_FOLDERS_KEY, JSON.stringify(next));
  } catch {
    // Ignore storage errors (private mode / quota).
  }
}

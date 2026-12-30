import { create } from "zustand";

interface ThreadSkillsStoreState {
  overridesByThreadKey: Record<string, Record<string, boolean>>;
  loadedByThreadKey: Record<string, boolean>;
  setThreadOverrides: (threadKey: string, overrides: Record<string, boolean>) => void;
  clearThreadOverrides: (threadKey: string) => void;
}

export const useThreadSkillsStore = create<ThreadSkillsStoreState>((set) => ({
  overridesByThreadKey: {},
  loadedByThreadKey: {},
  setThreadOverrides: (threadKey, overrides) =>
    set((state) => ({
      overridesByThreadKey: {
        ...state.overridesByThreadKey,
        [threadKey]: { ...overrides },
      },
      loadedByThreadKey: {
        ...state.loadedByThreadKey,
        [threadKey]: true,
      },
    })),
  clearThreadOverrides: (threadKey) =>
    set((state) => {
      const nextOverrides = { ...state.overridesByThreadKey };
      delete nextOverrides[threadKey];
      return {
        overridesByThreadKey: nextOverrides,
        loadedByThreadKey: {
          ...state.loadedByThreadKey,
          [threadKey]: true,
        },
      };
    }),
}));

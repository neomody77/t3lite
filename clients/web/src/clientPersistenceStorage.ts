import { ClientSettingsSchema, type ClientSettings } from "@t3tools/contracts";

import { getLocalStorageItem, setLocalStorageItem } from "./hooks/useLocalStorage";

const CLIENT_SETTINGS_STORAGE_KEY = "t3code:client-settings:v1";
const SYSTEM_BROWSER_LINK_DEFAULT_MIGRATED_KEY = "t3lite:system-browser-links-default:v1";

function hasWindow(): boolean {
  return typeof window !== "undefined";
}

export function readBrowserClientSettings(): ClientSettings | null {
  if (!hasWindow()) {
    return null;
  }

  let settings = getLocalStorageItem(CLIENT_SETTINGS_STORAGE_KEY, ClientSettingsSchema);
  if (settings === null) {
    return null;
  }
  try {
    if (window.localStorage.getItem(SYSTEM_BROWSER_LINK_DEFAULT_MIGRATED_KEY) !== "1") {
      window.localStorage.setItem(SYSTEM_BROWSER_LINK_DEFAULT_MIGRATED_KEY, "1");
      if (settings.browserLinkTarget !== "system" || settings.pullRequestLinksOpenInApp !== false) {
        settings = {
          ...settings,
          browserLinkTarget: "system",
          pullRequestLinksOpenInApp: false,
        };
        writeBrowserClientSettings(settings);
      }
    }
  } catch {
    // Ignore storage migration failures so readable settings stay usable.
  }
  return settings;
}

export function writeBrowserClientSettings(settings: ClientSettings): void {
  if (!hasWindow()) {
    return;
  }

  setLocalStorageItem(CLIENT_SETTINGS_STORAGE_KEY, settings, ClientSettingsSchema);
}

/** Storage events fire only for other tabs' writes; a null key means storage was cleared. */
export function subscribeBrowserClientSettingsWrites(onChange: () => void): () => void {
  if (!hasWindow()) {
    return () => undefined;
  }
  const handleStorage = (event: StorageEvent) => {
    if (event.key === CLIENT_SETTINGS_STORAGE_KEY || event.key === null) {
      onChange();
    }
  };
  const target = window;
  target.addEventListener("storage", handleStorage);
  return () => target.removeEventListener("storage", handleStorage);
}

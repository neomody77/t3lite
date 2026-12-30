package tshell

import (
	"encoding/json"
	"fmt"
)

type BootstrapOptions struct {
	AppID          string
	AppName        string
	Permissions    []Permission
	LegacyT3Bridge bool
	DragBarHeight  int
}

const commonWindowHandlersJS = `
  const INTERACTIVE_SELECTOR =
    'button, a, input, textarea, select, [role="button"], [role="tab"], [role="menuitem"], [contenteditable], [data-no-drag], [data-slot="button"]';
  window.addEventListener("mousedown", (event) => {
    if (event.button !== 0 || event.clientY > %d) return;
    const target = event.target;
    if (target instanceof Element && target.closest(INTERACTIVE_SELECTOR)) return;
    if (event.detail === 1) {
      post({ action: "shell.startWindowDrag" });
    } else if (event.detail === 2) {
      post({ action: "shell.toggleMaximize" });
    }
  }, true);

  const EDITABLE_SELECTOR =
    'textarea, [contenteditable]:not([contenteditable="false"]), input:not([type="checkbox"]):not([type="radio"]):not([type="button"]):not([type="submit"]):not([type="reset"]):not([type="range"]):not([type="color"]):not([type="file"])';
  function isPointInSelection(x, y) {
    const selection = window.getSelection?.();
    if (!selection || selection.isCollapsed || selection.rangeCount === 0) return false;
    const margin = 2;
    for (let i = 0; i < selection.rangeCount; i += 1) {
      const rects = selection.getRangeAt(i).getClientRects();
      for (let j = 0; j < rects.length; j += 1) {
        const rect = rects[j];
        if (
          rect.width > 0 &&
          rect.height > 0 &&
          x >= rect.left - margin &&
          x <= rect.right + margin &&
          y >= rect.top - margin &&
          y <= rect.bottom + margin
        ) {
          return true;
        }
      }
    }
    return false;
  }
  let hasUserSelection = false;
  function updateUserSelection() {
    const selection = window.getSelection?.();
    hasUserSelection = Boolean(
      selection &&
      !selection.isCollapsed &&
      selection.rangeCount > 0 &&
      selection.toString().length > 0
    );
  }
  window.addEventListener("mousedown", (event) => {
    if (event.button === 0) {
      hasUserSelection = false;
    }
  }, true);
  window.addEventListener("mouseup", (event) => {
    if (event.button === 0) {
      updateUserSelection();
    }
  }, true);
  window.addEventListener("keyup", updateUserSelection, true);
  window.addEventListener("contextmenu", (event) => {
    if (event.defaultPrevented) return;
    const target = event.target;
    const isEditable = target instanceof Element && Boolean(target.closest(EDITABLE_SELECTOR));
    if (!isEditable && (!hasUserSelection || !isPointInSelection(event.clientX, event.clientY))) {
      event.preventDefault();
    }
  });
`

func BuildBootstrapScript(opts BootstrapOptions) string {
	dragHeight := opts.DragBarHeight
	if dragHeight <= 0 {
		dragHeight = 42
	}
	perms := opts.Permissions
	if perms == nil {
		perms = []Permission{}
	}
	permsJSON, _ := json.Marshal(perms)
	appIDJSON, _ := json.Marshal(opts.AppID)
	appNameJSON, _ := json.Marshal(opts.AppName)

	legacyAlias := ""
	if opts.LegacyT3Bridge {
		legacyAlias = `
  window.__t3NativeMacInternal = internal;
  window.__t3NativeMac = sdk;`
	}

	windowHandlers := fmt.Sprintf(commonWindowHandlersJS, dragHeight)

	return fmt.Sprintf(`(() => {
  try {
    window.webkit?.messageHandlers?.external?.postMessage("wails:runtime:ready");
  } catch {}
  if (window.__tshell) return;

  const pending = new Map();
  let nextId = 1;
  let fullscreenState = false;
  const openUrlListeners = new Set();
  const handlesClosedListeners = new Set();
  const fullscreenListeners = new Set();
  const openUrlBuffer = [];
  const grantedPermissions = Object.freeze(%s);
  const permissionSet = new Set(grantedPermissions);

  function post(payload) {
    window.webkit.messageHandlers.external.postMessage(JSON.stringify(payload));
  }

  function invoke(action, params) {
    return new Promise((resolve, reject) => {
      const id = nextId++;
      pending.set(id, { resolve, reject });
      post({ id, action, params: params || {} });
    });
  }

  const internal = {
    resolve(id, value) {
      const entry = pending.get(id);
      if (!entry) return;
      pending.delete(id);
      entry.resolve(value);
    },
    reject(id, message) {
      const entry = pending.get(id);
      if (!entry) return;
      pending.delete(id);
      entry.reject(new Error(message || "Native bridge error"));
    },
    emitOpenUrl(url) {
      if (openUrlListeners.size === 0) {
        openUrlBuffer.push(url);
        return;
      }
      for (const listener of openUrlListeners) {
        try { listener(url); } catch {}
      }
    },
    emitHandlesClosed(handles) {
      for (const listener of handlesClosedListeners) {
        try { listener(handles); } catch {}
      }
    },
    emitFullscreen(value) {
      fullscreenState = Boolean(value);
      for (const listener of fullscreenListeners) {
        try { listener(fullscreenState); } catch {}
      }
    },
  };

  const sdk = {
    version: 1,
    platform: "darwin",
    app: Object.freeze({
      id: %s,
      name: %s,
      permissions: grantedPermissions,
    }),
    hasPermission: (perm) => permissionSet.has(perm),
    tailcat: {
      createIdentity: () => invoke("tailcat.createIdentity"),
      open: (address, remotePort, identity) =>
        invoke("tailcat.open", { address, remotePort, identity }),
      close: (handle) => invoke("tailcat.close", { handle }),
      closeAll: () => invoke("tailcat.closeAll"),
      path: (handle) => invoke("tailcat.path", { handle }),
      describeAddress: (address) => invoke("tailcat.describeAddress", { address }),
      isHandleOpen: (handle) => invoke("tailcat.isHandleOpen", { handle }),
      onHandlesClosed(listener) {
        handlesClosedListeners.add(listener);
        return () => handlesClosedListeners.delete(listener);
      },
    },
    secrets: {
      getItem: (key) => invoke("secrets.get", { key }),
      setItem: (key, value) => invoke("secrets.set", { key, value }).then(() => undefined),
      removeItem: (key) => invoke("secrets.delete", { key }).then(() => undefined),
    },
    shell: {
      openExternal: (url) => invoke("shell.openExternal", { url }),
      pickFolder: (options) => invoke("shell.pickFolder", options || {}),
      download: (options) => invoke("shell.download", options || {}),
      openLauncher: () => invoke("shell.openLauncher"),
      onOpenUrl(listener) {
        openUrlListeners.add(listener);
        if (openUrlBuffer.length > 0) {
          const flushed = openUrlBuffer.splice(0, openUrlBuffer.length);
          Promise.resolve().then(() => {
            for (const url of flushed) {
              try { listener(url); } catch {}
            }
          });
        }
        return () => openUrlListeners.delete(listener);
      },
      isFullscreen: () => fullscreenState,
      onFullscreenChange(listener) {
        fullscreenListeners.add(listener);
        return () => fullscreenListeners.delete(listener);
      },
      startWindowDrag: () => post({ action: "shell.startWindowDrag" }),
      toggleMaximize: () => post({ action: "shell.toggleMaximize" }),
    },
  };

  window.__tshellInternal = internal;
  window.__tshell = sdk;%s
%s
})();`, string(permsJSON), string(appIDJSON), string(appNameJSON), legacyAlias, windowHandlers)
}

func BuildLauncherBootstrapScript() string {
	windowHandlers := fmt.Sprintf(commonWindowHandlersJS, 42)
	return fmt.Sprintf(`(() => {
  try {
    window.webkit?.messageHandlers?.external?.postMessage("wails:runtime:ready");
  } catch {}
  function post(payload) {
    window.webkit.messageHandlers.external.postMessage(JSON.stringify(payload));
  }
%s
})();`, windowHandlers)
}

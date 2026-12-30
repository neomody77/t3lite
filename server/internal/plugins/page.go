package plugins

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const maxPageAssetBytes = 4 << 20

var (
	stylesheetLinkPattern = regexp.MustCompile(`(?is)<link\s+[^>]*rel=["']stylesheet["'][^>]*href=["']([^"']+)["'][^>]*>`)
	stylesheetHrefFirst   = regexp.MustCompile(`(?is)<link\s+[^>]*href=["']([^"']+)["'][^>]*rel=["']stylesheet["'][^>]*>`)
	scriptSrcPattern      = regexp.MustCompile(`(?is)<script\s+[^>]*src=["']([^"']+)["'][^>]*>\s*</script>`)
	headClosePattern      = regexp.MustCompile(`(?is)</head>`)
)

func safeContainedFile(rootDir, rel string) (string, bool) {
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) || filepath.IsAbs(trimmed) {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http:") || strings.HasPrefix(lower, "https:") || strings.HasPrefix(lower, "//") || strings.HasPrefix(lower, "data:") {
		return "", false
	}
	if idx := strings.IndexAny(trimmed, "?#"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", false
	}
	absRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		absRoot, err = filepath.Abs(rootDir)
		if err != nil {
			return "", false
		}
	}
	candidate := filepath.Join(absRoot, cleaned)
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", false
	}
	relCheck, err := filepath.Rel(absRoot, resolved)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return "", false
	}
	return resolved, true
}

func readContainedAsset(rootDir, baseDir, ref string) (string, bool) {
	if strings.TrimSpace(ref) == "" {
		return "", false
	}
	lower := strings.ToLower(strings.TrimSpace(ref))
	if strings.HasPrefix(lower, "http:") || strings.HasPrefix(lower, "https:") || strings.HasPrefix(lower, "//") || strings.HasPrefix(lower, "data:") {
		return "", false
	}
	if filepath.IsAbs(ref) {
		return "", false
	}
	joined := filepath.Join(baseDir, ref)
	relToRoot, err := filepath.Rel(rootDir, joined)
	if err != nil {
		return "", false
	}
	resolved, ok := safeContainedFile(rootDir, relToRoot)
	if !ok {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || info.Size() > maxPageAssetBytes {
		return "", false
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", false
	}
	return string(data), true
}

func inlinePageAssets(pluginDir, entryPath, html string) string {
	entryDir := filepath.Dir(entryPath)
	replaceStyle := func(match string, href string) string {
		css, ok := readContainedAsset(pluginDir, entryDir, href)
		if !ok {
			return match
		}
		safe := strings.ReplaceAll(css, "</style", "<\\/style")
		return "<style>\n" + safe + "\n</style>"
	}
	out := stylesheetLinkPattern.ReplaceAllStringFunc(html, func(m string) string {
		sub := stylesheetLinkPattern.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		return replaceStyle(m, sub[1])
	})
	out = stylesheetHrefFirst.ReplaceAllStringFunc(out, func(m string) string {
		sub := stylesheetHrefFirst.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		return replaceStyle(m, sub[1])
	})
	out = scriptSrcPattern.ReplaceAllStringFunc(out, func(m string) string {
		sub := scriptSrcPattern.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		js, ok := readContainedAsset(pluginDir, entryDir, sub[1])
		if !ok {
			return m
		}
		safe := strings.ReplaceAll(js, "</script", "<\\/script")
		return "<script>\n" + safe + "\n</script>"
	})
	return out
}

func pluginBootstrapScript(pluginID, pageID string) string {
	// Escaped safely because pluginID/pageID are injected via %q.
	return fmt.Sprintf(`<script>
(function(){
  if (window.t3Plugin) return;
  var pluginId = %q;
  var pageId = %q;
  var seq = 1;
  var pending = Object.create(null);
  var context = null;
  var themeListeners = [];
  var contextListeners = [];
  var headerActionListeners = [];
  var routeListeners = [];
  var backListeners = [];
  var applyTheme = function(theme) {
    if (!theme || typeof theme !== "object") return;
    var root = document.documentElement;
    if (theme.appearance) {
      root.dataset.t3Appearance = theme.appearance;
      root.style.colorScheme = theme.appearance === "dark" ? "dark" : "light";
    }
    var vars = theme.variables || theme;
    if (vars && typeof vars === "object") {
      Object.keys(vars).forEach(function(k) {
        if (k.indexOf("--") === 0 && typeof vars[k] === "string") {
          root.style.setProperty(k, vars[k]);
        }
      });
    }
  };
  var post = function(payload) {
    if (window.ReactNativeWebView && typeof window.ReactNativeWebView.postMessage === "function") {
      window.ReactNativeWebView.postMessage(JSON.stringify(payload));
    } else if (window.parent && window.parent !== window) {
      window.parent.postMessage(payload, "*");
    }
  };
  var handleHostMessage = function(msg) {
    if (!msg || typeof msg !== "object" || msg.__t3Plugin !== 1) return;
    if (msg.type === "callResult" || msg.type === "hostActionResult") {
      var entry = pending[msg.id];
      if (!entry) return;
      delete pending[msg.id];
      if (msg.error) entry.reject(new Error(typeof msg.error === "string" ? msg.error : (msg.error.message || "Plugin request failed")));
      else entry.resolve(msg.result);
    } else if (msg.type === "theme") {
      applyTheme(msg.theme);
      if (context) context.theme = msg.theme;
      themeListeners.forEach(function(fn) { try { fn(msg.theme); } catch (_) {} });
    } else if (msg.type === "context") {
      context = msg.context || null;
      if (context && context.theme) applyTheme(context.theme);
      contextListeners.forEach(function(fn) { try { fn(context); } catch (_) {} });
    } else if (msg.type === "headerAction") {
      var actionId = typeof msg.actionId === "string" ? msg.actionId : "";
      if (actionId) {
        headerActionListeners.forEach(function(fn) { try { fn(actionId); } catch (_) {} });
      }
    } else if (msg.type === "route") {
      var nextRoute = msg.route || { path: "", params: {} };
      if (context) context.route = nextRoute;
      routeListeners.forEach(function(fn) { try { fn(nextRoute); } catch (_) {} });
    } else if (msg.type === "back") {
      backListeners.forEach(function(fn) { try { fn(); } catch (_) {} });
    }
  };
  window.addEventListener("message", function(event) {
    if (window.ReactNativeWebView || event.source === window.parent) {
      handleHostMessage(event.data);
    }
  });
  window.__t3PluginReceive = handleHostMessage;
  var request = function(type, extra) {
    return new Promise(function(resolve, reject) {
      var id = "p" + (seq++);
      pending[id] = { resolve: resolve, reject: reject };
      var msg = { __t3Plugin: 1, type: type, id: id, pluginId: pluginId, pageId: pageId };
      if (extra) {
        Object.keys(extra).forEach(function(k) { msg[k] = extra[k]; });
      }
      post(msg);
    });
  };
  window.t3Plugin = {
    pluginId: pluginId,
    pageId: pageId,
    call: function(method, params) {
      return request("call", { method: method, params: params });
    },
    getContext: function() {
      return context ? Promise.resolve(context) : request("getContext");
    },
    onThemeChange: function(fn) {
      if (typeof fn !== "function") return function() {};
      themeListeners.push(fn);
      if (context && context.theme) { try { fn(context.theme); } catch (_) {} }
      return function() { themeListeners = themeListeners.filter(function(f) { return f !== fn; }); };
    },
    onContextChange: function(fn) {
      if (typeof fn !== "function") return function() {};
      contextListeners.push(fn);
      if (context) { try { fn(context); } catch (_) {} }
      return function() { contextListeners = contextListeners.filter(function(f) { return f !== fn; }); };
    },
    onHeaderAction: function(fn) {
      if (typeof fn !== "function") return function() {};
      headerActionListeners.push(fn);
      return function() { headerActionListeners = headerActionListeners.filter(function(f) { return f !== fn; }); };
    },
    onRouteChange: function(fn) {
      if (typeof fn !== "function") return function() {};
      routeListeners.push(fn);
      if (context && context.route) { try { fn(context.route); } catch (_) {} }
      return function() { routeListeners = routeListeners.filter(function(f) { return f !== fn; }); };
    },
    onBack: function(fn) {
      if (typeof fn !== "function") return function() {};
      backListeners.push(fn);
      return function() { backListeners = backListeners.filter(function(f) { return f !== fn; }); };
    },
    host: {
      startThread: function(payload) { return request("hostAction", { action: "startThread", payload: payload || {} }); },
      openThread: function(payload) { return request("hostAction", { action: "openThread", payload: payload || {} }); },
      addProject: function(payload) { return request("hostAction", { action: "addProject", payload: payload || {} }); },
      openPlugin: function(payload) { return request("hostAction", { action: "openPlugin", payload: payload || {} }); },
      setDashboard: function(payload) { return request("hostAction", { action: "setDashboard", payload: payload || {} }); },
      listWorkingSessions: function(payload) { return request("hostAction", { action: "listWorkingSessions", payload: payload || {} }); },
      notify: function(payload) { return request("hostAction", { action: "notify", payload: payload || {} }); },
      setHeader: function(payload) { return request("hostAction", { action: "setHeader", payload: payload || {} }); },
      setRoute: function(payload) { return request("hostAction", { action: "setRoute", payload: payload || {} }); },
      setBackState: function(payload) { return request("hostAction", { action: "setBackState", payload: payload || {} }); },
      openExternal: function(url) { return request("hostAction", { action: "openExternal", payload: typeof url === "string" ? { url: url } : (url || {}) }); },
      saveFile: function(payload) { return request("hostAction", { action: "saveFile", payload: payload || {} }); }
    }
  };
  document.addEventListener("click", function(event) {
    if (event.defaultPrevented) return;
    var target = event.target;
    if (!target || typeof target.closest !== "function") return;
    var anchor = target.closest("a[href]");
    if (!anchor) return;
    var rawHref = (anchor.getAttribute("href") || "").trim();
    if (!rawHref || rawHref.charAt(0) === "#") return;
    if (!/^(?:https?|mailto):/i.test(rawHref)) return;
    var href = anchor.href || rawHref;
    if (!/^(?:https?|mailto):/i.test(href)) return;
    event.preventDefault();
    window.t3Plugin.host.openExternal(href);
  });
  post({ __t3Plugin: 1, type: "ready", pluginId: pluginId, pageId: pageId });
})();
</script>`, pluginID, pageID)
}

func injectBootstrap(html, pluginID, pageID string) string {
	script := pluginBootstrapScript(pluginID, pageID)
	if headClosePattern.MatchString(html) {
		replaced := false
		return headClosePattern.ReplaceAllStringFunc(html, func(m string) string {
			if replaced {
				return m
			}
			replaced = true
			return script + "\n" + m
		})
	}
	return script + "\n" + html
}

import Cocoa
import WebKit

private let defaultWebPort = 49371
private let bridgeHandlerName = "t3NativeMac"

final class HelperProcess {
    private let helperURL: URL
    private let webDirURL: URL
    private let port: Int
    private let updateURL: String?
    private let allowLocalHTTP: Bool
    private let queue = DispatchQueue(label: "cc.shdev.t3lite.helper")

    private var process: Process?
    private var stdinHandle: FileHandle?
    private var stdoutHandle: FileHandle?
    private var stderrHandle: FileHandle?
    private var buffer = Data()
    private var nextRequestId = 1
    private var pending: [Int: (Result<Any?, Error>) -> Void] = [:]
    private var shuttingDown = false
    private var restartCount = 0

    var onReady: ((URL) -> Void)?
    var onHandlesClosed: (([String]) -> Void)?
    var onWebUpdateState: (([String: Any]) -> Void)?

    init(
        helperURL: URL,
        webDirURL: URL,
        port: Int = defaultWebPort,
        updateURL: String? = nil,
        allowLocalHTTP: Bool = false
    ) {
        self.helperURL = helperURL
        self.webDirURL = webDirURL
        self.port = port
        self.updateURL = updateURL
        self.allowLocalHTTP = allowLocalHTTP
    }

    func start() {
        queue.async { [weak self] in
            self?.spawnLocked()
        }
    }

    func stop() {
        queue.sync {
            shuttingDown = true
            stdoutHandle?.readabilityHandler = nil
            stderrHandle?.readabilityHandler = nil
            try? stdinHandle?.close()
            stdinHandle = nil
            guard let proc = process else { return }
            let deadline = Date().addingTimeInterval(1.5)
            while proc.isRunning && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.05)
            }
            if proc.isRunning {
                proc.terminate()
            }
            process = nil
            failPendingLocked(message: "Helper stopped.")
        }
    }

    func call(method: String, params: [String: Any] = [:], completion: @escaping (Result<Any?, Error>) -> Void) {
        queue.async { [weak self] in
            guard let self = self else { return }
            guard let handle = self.stdinHandle, self.process?.isRunning == true else {
                completion(.failure(Self.makeError("Native helper is unavailable.")))
                return
            }
            let id = self.nextRequestId
            self.nextRequestId += 1
            let payload: [String: Any] = [
                "id": id,
                "method": method,
                "params": params,
            ]
            guard var data = try? JSONSerialization.data(withJSONObject: payload) else {
                completion(.failure(Self.makeError("Could not encode helper request.")))
                return
            }
            data.append(0x0A)
            self.pending[id] = completion
            do {
                try handle.write(contentsOf: data)
            } catch {
                self.pending.removeValue(forKey: id)
                completion(.failure(error))
            }
        }
    }

    private func spawnLocked() {
        guard !shuttingDown else { return }
        let proc = Process()
        proc.executableURL = helperURL
        var args = [
            "--web-dir", webDirURL.path,
            "--port", String(port),
        ]
        if let updateURL = updateURL, !updateURL.isEmpty {
            args.append(contentsOf: ["--update-url", updateURL])
        }
        if allowLocalHTTP {
            args.append("--allow-local-http")
        }
        proc.arguments = args

        let inPipe = Pipe()
        let outPipe = Pipe()
        let errPipe = Pipe()
        proc.standardInput = inPipe
        proc.standardOutput = outPipe
        proc.standardError = errPipe

        buffer.removeAll(keepingCapacity: true)
        stdinHandle = inPipe.fileHandleForWriting
        stdoutHandle = outPipe.fileHandleForReading
        stderrHandle = errPipe.fileHandleForReading

        stdoutHandle?.readabilityHandler = { [weak self] handle in
            let chunk = handle.availableData
            if chunk.isEmpty {
                handle.readabilityHandler = nil
                return
            }
            self?.queue.async {
                self?.consumeStdoutLocked(chunk)
            }
        }
        stderrHandle?.readabilityHandler = { handle in
            let chunk = handle.availableData
            if chunk.isEmpty {
                handle.readabilityHandler = nil
            }
            // Drain stderr without echoing any potentially sensitive diagnostics.
        }

        proc.terminationHandler = { [weak self] _ in
            self?.queue.async {
                guard let self = self else { return }
                self.stdoutHandle?.readabilityHandler = nil
                self.stderrHandle?.readabilityHandler = nil
                self.stdinHandle = nil
                self.process = nil
                self.failPendingLocked(message: "Native helper exited.")
                let notify = self.onHandlesClosed
                DispatchQueue.main.async {
                    notify?([])
                }
                if !self.shuttingDown && self.restartCount < 5 {
                    self.restartCount += 1
                    self.queue.asyncAfter(deadline: .now() + 0.5) { [weak self] in
                        self?.spawnLocked()
                    }
                }
            }
        }

        do {
            try proc.run()
            process = proc
        } catch {
            NSLog("T3Lite: failed to launch helper: %@", error.localizedDescription)
        }
    }

    private func consumeStdoutLocked(_ chunk: Data) {
        buffer.append(chunk)
        while let newline = buffer.firstIndex(of: 0x0A) {
            let lineData = buffer.subdata(in: buffer.startIndex..<newline)
            buffer.removeSubrange(buffer.startIndex...newline)
            guard !lineData.isEmpty,
                  let obj = try? JSONSerialization.jsonObject(with: lineData) as? [String: Any] else {
                continue
            }
            if let event = obj["event"] as? String {
                if event == "ready",
                   let webUrlText = obj["webUrl"] as? String,
                   let url = URL(string: webUrlText) {
                    restartCount = 0
                    let callback = onReady
                    DispatchQueue.main.async {
                        callback?(url)
                    }
                    continue
                }
                if event == "webUpdate.state",
                   let state = obj["state"] as? [String: Any] {
                    let callback = onWebUpdateState
                    DispatchQueue.main.async {
                        callback?(state)
                    }
                    continue
                }
            }
            guard let idNumber = obj["id"] as? NSNumber else { continue }
            let id = idNumber.intValue
            guard let completion = pending.removeValue(forKey: id) else { continue }
            if let errText = obj["error"] as? String, !errText.isEmpty {
                completion(.failure(Self.makeError(errText)))
            } else {
                let value = obj["result"]
                completion(.success(value is NSNull ? nil : value))
            }
        }
    }

    private func failPendingLocked(message: String) {
        let error = Self.makeError(message)
        let callbacks = pending.values
        pending.removeAll()
        for cb in callbacks {
            cb(.failure(error))
        }
    }

    private static func makeError(_ message: String) -> NSError {
        NSError(domain: "cc.shdev.t3lite.helper", code: 1, userInfo: [NSLocalizedDescriptionKey: message])
    }
}

private let bridgeBootstrapScript = """
(() => {
  if (window.__t3NativeMac) return;
  const pending = new Map();
  let nextId = 1;
  let fullscreenState = false;
  const openUrlListeners = new Set();
  const handlesClosedListeners = new Set();
  const fullscreenListeners = new Set();
  const webUpdateStateListeners = new Set();
  const checkForUpdatesListeners = new Set();
  const openUrlBuffer = [];

  function post(payload) {
    window.webkit.messageHandlers.\(bridgeHandlerName).postMessage(payload);
  }

  function invoke(action, params) {
    return new Promise((resolve, reject) => {
      const id = nextId++;
      pending.set(id, { resolve, reject });
      post({ id, action, params: params || {} });
    });
  }

  window.__t3NativeMacInternal = {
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
    emitWebUpdateState(state) {
      for (const listener of webUpdateStateListeners) {
        try { listener(state); } catch {}
      }
    },
    emitCheckForUpdates() {
      for (const listener of checkForUpdatesListeners) {
        try { listener(); } catch {}
      }
    },
  };

  window.__t3NativeMac = {
    platform: "darwin",
    tailcat: {
      createIdentity: () => invoke("tailcat.createIdentity"),
      open: (address, remotePort, identity) =>
        invoke("tailcat.open", { address, remotePort, identity }),
      close: (handle) => invoke("tailcat.close", { handle }),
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
    webUpdate: {
      getState: () => invoke("webUpdate.getState"),
      check: (options) => invoke("webUpdate.check", options || {}),
      download: () => invoke("webUpdate.download"),
      apply: () => invoke("webUpdate.apply"),
      resetToBundled: () => invoke("webUpdate.resetToBundled"),
      onStateChange(listener) {
        webUpdateStateListeners.add(listener);
        return () => webUpdateStateListeners.delete(listener);
      },
      onCheckRequested(listener) {
        checkForUpdatesListeners.add(listener);
        return () => checkForUpdatesListeners.delete(listener);
      },
    },
  };

  const INTERACTIVE_SELECTOR =
    'button, a, input, textarea, select, [role="button"], [role="tab"], [role="menuitem"], [contenteditable], [data-no-drag], [data-slot="button"]';
  window.addEventListener("mousedown", (event) => {
    if (event.button !== 0 || event.clientY > 42) return;
    const target = event.target;
    if (target instanceof Element && target.closest(INTERACTIVE_SELECTOR)) return;
    if (event.detail === 1) {
      post({ action: "shell.startWindowDrag" });
    } else if (event.detail === 2) {
      post({ action: "shell.toggleMaximize" });
    }
  }, true);
})();
"""

final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate, WKScriptMessageHandler, WKNavigationDelegate, WKUIDelegate {
    private var window: NSWindow!
    private var webView: WKWebView!
    private var helper: HelperProcess!
    private var webURL: URL?
    private var pendingOpenURLs: [String] = []
    private var pageLoaded = false

    func applicationDidFinishLaunching(_ notification: Notification) {
        setupMenus()
        setupWindowAndWebView()
        setupHelper()
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        if !flag {
            window?.makeKeyAndOrderFront(nil)
        }
        return true
    }

    func applicationWillTerminate(_ notification: Notification) {
        helper?.stop()
    }

    func application(_ application: NSApplication, open urls: [URL]) {
        for url in urls {
            emitOpenURL(url.absoluteString)
        }
    }

    private func setupHelper() {
        guard let execDir = Bundle.main.executableURL?.deletingLastPathComponent(),
              let resourcesDir = Bundle.main.resourceURL else {
            showFatalAlert("Missing application bundle resources.")
            return
        }
        let helperURL = execDir.appendingPathComponent("t3lite-mac-helper")
        let webDirURL = resourcesDir.appendingPathComponent("web")
        let envUpdateURL = ProcessInfo.processInfo.environment["T3LITE_MACOS_UPDATE_URL"]?.trimmingCharacters(in: .whitespacesAndNewlines)
        let plistUpdateURL = (Bundle.main.object(forInfoDictionaryKey: "T3LiteWebUpdateURL") as? String)?.trimmingCharacters(in: .whitespacesAndNewlines)
        let updateURL = (envUpdateURL?.isEmpty == false) ? envUpdateURL : plistUpdateURL
        let allowLocalHTTP = ProcessInfo.processInfo.environment["T3LITE_MACOS_UPDATE_ALLOW_LOCAL_HTTP"] == "1"
            || (Bundle.main.object(forInfoDictionaryKey: "T3LiteWebUpdateAllowLocalHTTP") as? Bool) == true
        helper = HelperProcess(
            helperURL: helperURL,
            webDirURL: webDirURL,
            port: defaultWebPort,
            updateURL: updateURL,
            allowLocalHTTP: allowLocalHTTP
        )
        helper.onReady = { [weak self] url in
            guard let self = self else { return }
            let needsLoad = self.webURL == nil
            self.webURL = url
            if needsLoad {
                self.webView.load(URLRequest(url: url))
            }
        }
        helper.onHandlesClosed = { [weak self] handles in
            self?.callJSEvent(method: "emitHandlesClosed", payload: handles)
        }
        helper.onWebUpdateState = { [weak self] state in
            self?.callJSEvent(method: "emitWebUpdateState", payload: state)
        }
        helper.start()
    }

    private func setupWindowAndWebView() {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = WKWebsiteDataStore.default()
        config.preferences.setValue(true, forKey: "developerExtrasEnabled")

        let contentController = WKUserContentController()
        contentController.addUserScript(
            WKUserScript(
                source: bridgeBootstrapScript,
                injectionTime: .atDocumentStart,
                forMainFrameOnly: true
            )
        )
        contentController.add(self, name: bridgeHandlerName)
        config.userContentController = contentController

        let rect = NSRect(x: 0, y: 0, width: 1280, height: 860)
        window = NSWindow(
            contentRect: rect,
            styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = "T3Lite"
        window.minSize = NSSize(width: 900, height: 600)
        window.titlebarAppearsTransparent = true
        window.titleVisibility = .hidden
        if #available(macOS 11.0, *) {
            window.titlebarSeparatorStyle = .none
        }
        window.isReleasedWhenClosed = false
        window.delegate = self
        if !window.setFrameAutosaveName("T3LiteMainWindow") {
            window.center()
        }

        webView = WKWebView(frame: rect, configuration: config)
        webView.navigationDelegate = self
        webView.uiDelegate = self
        webView.autoresizingMask = [.width, .height]
        if #available(macOS 13.3, *) {
            webView.isInspectable = true
        }
        window.contentView = webView
        window.makeKeyAndOrderFront(nil)
        layoutTrafficLights()
        NSApp.activate(ignoringOtherApps: true)
    }

    private func layoutTrafficLights() {
        let buttons: [(NSWindow.ButtonType, CGFloat)] = [
            (.closeButton, 14.0),
            (.miniaturizeButton, 34.0),
            (.zoomButton, 54.0),
        ]
        for (type, x) in buttons {
            guard let button = window.standardWindowButton(type),
                  let superview = button.superview else { continue }
            let y = max(2.0, superview.bounds.height - 20.0 - button.frame.height / 2.0)
            button.setFrameOrigin(NSPoint(x: x, y: y))
        }
    }

    private func setupMenus() {
        let mainMenu = NSMenu()

        // App menu
        let appMenuItem = NSMenuItem()
        let appMenu = NSMenu()
        appMenu.addItem(withTitle: "About T3Lite", action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: "")
        let checkUpdatesItem = NSMenuItem(title: "Check for Updates…", action: #selector(checkForUpdatesFromMenu), keyEquivalent: "")
        checkUpdatesItem.target = self
        appMenu.addItem(checkUpdatesItem)
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "Hide T3Lite", action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        let hideOthers = appMenu.addItem(withTitle: "Hide Others", action: #selector(NSApplication.hideOtherApplications(_:)), keyEquivalent: "h")
        hideOthers.keyEquivalentModifierMask = [.command, .option]
        appMenu.addItem(withTitle: "Show All", action: #selector(NSApplication.unhideAllApplications(_:)), keyEquivalent: "")
        appMenu.addItem(.separator())
        appMenu.addItem(withTitle: "Quit T3Lite", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        appMenuItem.submenu = appMenu
        mainMenu.addItem(appMenuItem)

        // File menu
        let fileMenuItem = NSMenuItem()
        let fileMenu = NSMenu(title: "File")
        fileMenu.addItem(withTitle: "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        fileMenuItem.submenu = fileMenu
        mainMenu.addItem(fileMenuItem)

        // Edit menu (required for Cmd+C/V/X/A/Z in WKWebView)
        let editMenuItem = NSMenuItem()
        let editMenu = NSMenu(title: "Edit")
        editMenu.addItem(withTitle: "Undo", action: Selector(("undo:")), keyEquivalent: "z")
        let redo = editMenu.addItem(withTitle: "Redo", action: Selector(("redo:")), keyEquivalent: "Z")
        redo.keyEquivalentModifierMask = [.command, .shift]
        editMenu.addItem(.separator())
        editMenu.addItem(withTitle: "Cut", action: #selector(NSText.cut(_:)), keyEquivalent: "x")
        editMenu.addItem(withTitle: "Copy", action: #selector(NSText.copy(_:)), keyEquivalent: "c")
        editMenu.addItem(withTitle: "Paste", action: #selector(NSText.paste(_:)), keyEquivalent: "v")
        editMenu.addItem(withTitle: "Select All", action: #selector(NSText.selectAll(_:)), keyEquivalent: "a")
        editMenuItem.submenu = editMenu
        mainMenu.addItem(editMenuItem)

        // View menu
        let viewMenuItem = NSMenuItem()
        let viewMenu = NSMenu(title: "View")
        let reloadItem = NSMenuItem(title: "Reload Page", action: #selector(reloadWebView), keyEquivalent: "r")
        reloadItem.target = self
        viewMenu.addItem(reloadItem)
        viewMenu.addItem(.separator())
        let zoomIn = NSMenuItem(title: "Zoom In", action: #selector(zoomInWebView), keyEquivalent: "+")
        zoomIn.target = self
        viewMenu.addItem(zoomIn)
        let zoomOut = NSMenuItem(title: "Zoom Out", action: #selector(zoomOutWebView), keyEquivalent: "-")
        zoomOut.target = self
        viewMenu.addItem(zoomOut)
        let zoomReset = NSMenuItem(title: "Actual Size", action: #selector(resetZoomWebView), keyEquivalent: "0")
        zoomReset.target = self
        viewMenu.addItem(zoomReset)
        viewMenu.addItem(.separator())
        let fullScreen = NSMenuItem(title: "Toggle Full Screen", action: #selector(NSWindow.toggleFullScreen(_:)), keyEquivalent: "f")
        fullScreen.keyEquivalentModifierMask = [.command, .control]
        viewMenu.addItem(fullScreen)
        viewMenuItem.submenu = viewMenu
        mainMenu.addItem(viewMenuItem)

        // Window menu
        let windowMenuItem = NSMenuItem()
        let windowMenu = NSMenu(title: "Window")
        windowMenu.addItem(withTitle: "Minimize", action: #selector(NSWindow.performMiniaturize(_:)), keyEquivalent: "m")
        windowMenu.addItem(withTitle: "Zoom", action: #selector(NSWindow.performZoom(_:)), keyEquivalent: "")
        windowMenuItem.submenu = windowMenu
        mainMenu.addItem(windowMenuItem)
        NSApp.windowsMenu = windowMenu

        NSApp.mainMenu = mainMenu
    }

    @objc private func reloadWebView() {
        webView?.reload()
    }

    @objc private func checkForUpdatesFromMenu() {
        window?.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        callJSEvent(method: "emitCheckForUpdates", payload: true)
    }

    private func reloadAfterWebUpdate() {
        guard let webView = webView else { return }
        let cacheTypes: Set<String> = [
            WKWebsiteDataTypeDiskCache,
            WKWebsiteDataTypeMemoryCache,
        ]
        webView.configuration.websiteDataStore.removeData(ofTypes: cacheTypes, modifiedSince: .distantPast) { [weak self] in
            DispatchQueue.main.async {
                guard let self = self, let webView = self.webView else { return }
                if webView.url != nil {
                    webView.reloadFromOrigin()
                } else if let url = self.webURL {
                    webView.load(URLRequest(url: url))
                }
            }
        }
    }

    @objc private func zoomInWebView() {
        webView?.pageZoom = min((webView?.pageZoom ?? 1.0) + 0.1, 2.0)
    }

    @objc private func zoomOutWebView() {
        webView?.pageZoom = max((webView?.pageZoom ?? 1.0) - 0.1, 0.6)
    }

    @objc private func resetZoomWebView() {
        webView?.pageZoom = 1.0
    }

    // MARK: - NSWindowDelegate
    func windowDidResize(_ notification: Notification) {
        layoutTrafficLights()
    }

    func windowDidEndLiveResize(_ notification: Notification) {
        layoutTrafficLights()
    }

    func windowDidEnterFullScreen(_ notification: Notification) {
        callJSEvent(method: "emitFullscreen", payload: true)
    }

    func windowDidExitFullScreen(_ notification: Notification) {
        DispatchQueue.main.async { [weak self] in
            self?.layoutTrafficLights()
        }
        callJSEvent(method: "emitFullscreen", payload: false)
    }

    // MARK: - WKScriptMessageHandler
    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard message.name == bridgeHandlerName,
              let body = message.body as? [String: Any],
              let action = body["action"] as? String else {
            return
        }
        let params = body["params"] as? [String: Any] ?? [:]
        let requestId = (body["id"] as? NSNumber)?.intValue

        switch action {
        case "shell.startWindowDrag":
            if let event = NSApp.currentEvent {
                window?.performDrag(with: event)
            }
            return
        case "shell.toggleMaximize":
            window?.zoom(nil)
            return
        case "shell.openExternal":
            guard let id = requestId else { return }
            guard let urlText = params["url"] as? String,
                  let url = URL(string: urlText),
                  let scheme = url.scheme?.lowercased(),
                  scheme == "http" || scheme == "https" || scheme == "mailto" else {
                resolveJS(id: id, value: false)
                return
            }
            let opened = NSWorkspace.shared.open(url)
            resolveJS(id: id, value: opened)
            return
        case "shell.pickFolder":
            guard let id = requestId else { return }
            let panel = NSOpenPanel()
            panel.canChooseDirectories = true
            panel.canChooseFiles = false
            panel.allowsMultipleSelection = false
            panel.canCreateDirectories = true
            if let title = params["title"] as? String, !title.isEmpty {
                panel.title = title
            }
            if let defaultPath = params["defaultPath"] as? String, !defaultPath.isEmpty {
                panel.directoryURL = URL(fileURLWithPath: defaultPath)
            }
            panel.beginSheetModal(for: window) { [weak self] response in
                if response == .OK, let path = panel.url?.path {
                    self?.resolveJS(id: id, value: path)
                } else {
                    self?.resolveJS(id: id, value: nil)
                }
            }
            return
        case "webUpdate.apply", "webUpdate.resetToBundled":
            guard let id = requestId else { return }
            helper.call(method: action, params: params) { [weak self] result in
                DispatchQueue.main.async {
                    switch result {
                    case .success(let value):
                        self?.resolveJS(id: id, value: value)
                        self?.reloadAfterWebUpdate()
                    case .failure(let error):
                        self?.rejectJS(id: id, message: error.localizedDescription)
                    }
                }
            }
            return
        default:
            break
        }

        guard let id = requestId else { return }
        helper.call(method: action, params: params) { [weak self] result in
            DispatchQueue.main.async {
                switch result {
                case .success(let value):
                    self?.resolveJS(id: id, value: value)
                case .failure(let error):
                    self?.rejectJS(id: id, message: error.localizedDescription)
                }
            }
        }
    }

    // MARK: - WKNavigationDelegate
    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        pageLoaded = true
        let isFull = window.styleMask.contains(.fullScreen)
        callJSEvent(method: "emitFullscreen", payload: isFull)
        if !pendingOpenURLs.isEmpty {
            let queued = pendingOpenURLs
            pendingOpenURLs.removeAll()
            for raw in queued {
                callJSEvent(method: "emitOpenUrl", payload: raw)
            }
        }
    }

    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationAction: WKNavigationAction,
        decisionHandler: @escaping (WKNavigationActionPolicy) -> Void
    ) {
        if let frame = navigationAction.targetFrame, !frame.isMainFrame {
            decisionHandler(.allow)
            return
        }
        guard let url = navigationAction.request.url else {
            decisionHandler(.cancel)
            return
        }
        let scheme = url.scheme?.lowercased() ?? ""
        if scheme == "about" || scheme == "blob" || scheme == "data" {
            decisionHandler(.allow)
            return
        }
        if scheme.hasPrefix("t3lite") || scheme.hasPrefix("t3code") {
            emitOpenURL(url.absoluteString)
            decisionHandler(.cancel)
            return
        }
        if isAppOrigin(url) {
            decisionHandler(.allow)
            return
        }
        if scheme == "http" || scheme == "https" {
            NSWorkspace.shared.open(url)
            decisionHandler(.cancel)
            return
        }
        decisionHandler(.cancel)
    }

    // MARK: - WKUIDelegate
    func webView(
        _ webView: WKWebView,
        createWebViewWith configuration: WKWebViewConfiguration,
        for navigationAction: WKNavigationAction,
        windowFeatures: WKWindowFeatures
    ) -> WKWebView? {
        if let url = navigationAction.request.url {
            let scheme = url.scheme?.lowercased() ?? ""
            if scheme == "http" || scheme == "https" {
                NSWorkspace.shared.open(url)
            } else if scheme.hasPrefix("t3lite") || scheme.hasPrefix("t3code") {
                emitOpenURL(url.absoluteString)
            }
        }
        return nil
    }

    func webView(
        _ webView: WKWebView,
        runOpenPanelWith parameters: WKOpenPanelParameters,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping ([URL]?) -> Void
    ) {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.canChooseDirectories = parameters.allowsDirectories
        panel.canChooseFiles = true
        panel.beginSheetModal(for: window) { response in
            completionHandler(response == .OK ? panel.urls : nil)
        }
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptAlertPanelWithMessage message: String,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping () -> Void
    ) {
        let alert = NSAlert()
        alert.messageText = message
        alert.addButton(withTitle: "OK")
        alert.beginSheetModal(for: window) { _ in completionHandler() }
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptConfirmPanelWithMessage message: String,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping (Bool) -> Void
    ) {
        let alert = NSAlert()
        alert.messageText = message
        alert.addButton(withTitle: "OK")
        alert.addButton(withTitle: "Cancel")
        alert.beginSheetModal(for: window) { response in
            completionHandler(response == .alertFirstButtonReturn)
        }
    }

    func webView(
        _ webView: WKWebView,
        runJavaScriptTextInputPanelWithPrompt prompt: String,
        defaultText: String?,
        initiatedByFrame frame: WKFrameInfo,
        completionHandler: @escaping (String?) -> Void
    ) {
        let alert = NSAlert()
        alert.messageText = prompt
        let field = NSTextField(frame: NSRect(x: 0, y: 0, width: 260, height: 24))
        field.stringValue = defaultText ?? ""
        alert.accessoryView = field
        alert.addButton(withTitle: "OK")
        alert.addButton(withTitle: "Cancel")
        alert.beginSheetModal(for: window) { response in
            completionHandler(response == .alertFirstButtonReturn ? field.stringValue : nil)
        }
    }

    // MARK: - Helpers
    private func isAppOrigin(_ url: URL) -> Bool {
        guard let base = webURL else { return false }
        return url.scheme?.lowercased() == base.scheme?.lowercased()
            && url.host?.lowercased() == base.host?.lowercased()
            && (url.port ?? defaultWebPort) == (base.port ?? defaultWebPort)
    }

    private func emitOpenURL(_ raw: String) {
        window?.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
        if pageLoaded {
            callJSEvent(method: "emitOpenUrl", payload: raw)
        } else {
            pendingOpenURLs.append(raw)
        }
    }

    private func resolveJS(id: Int, value: Any?) {
        let literal = jsonLiteral(value)
        webView?.evaluateJavaScript("window.__t3NativeMacInternal?.resolve(\(id), \(literal));", completionHandler: nil)
    }

    private func rejectJS(id: Int, message: String) {
        let literal = jsonLiteral(message)
        webView?.evaluateJavaScript("window.__t3NativeMacInternal?.reject(\(id), \(literal));", completionHandler: nil)
    }

    private func callJSEvent(method: String, payload: Any?) {
        let literal = jsonLiteral(payload)
        webView?.evaluateJavaScript("window.__t3NativeMacInternal?.\(method)(\(literal));", completionHandler: nil)
    }

    private func jsonLiteral(_ value: Any?) -> String {
        guard let value = value else { return "null" }
        if let dictOrArr = value as? [Any], let data = try? JSONSerialization.data(withJSONObject: dictOrArr),
           let str = String(data: data, encoding: .utf8) {
            return str
        }
        if let dict = value as? [String: Any], let data = try? JSONSerialization.data(withJSONObject: dict),
           let str = String(data: data, encoding: .utf8) {
            return str
        }
        if let data = try? JSONSerialization.data(withJSONObject: [value]),
           let str = String(data: data, encoding: .utf8),
           str.hasPrefix("[") && str.hasSuffix("]") {
            return String(str.dropFirst().dropLast())
        }
        return "null"
    }

    private func showFatalAlert(_ message: String) {
        let alert = NSAlert()
        alert.alertStyle = .critical
        alert.messageText = "T3Lite"
        alert.informativeText = message
        alert.runModal()
    }
}

let app = NSApplication.shared
app.setActivationPolicy(.regular)
let delegate = AppDelegate()
app.delegate = delegate
app.run()

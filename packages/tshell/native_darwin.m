//go:build darwin

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>
#import <Network/Network.h>
#import <objc/runtime.h>
#include <stdlib.h>
#include "native_darwin.h"

static char kTCProxyKey;
static char kTCLayoutObserverKey;
static char kTCFilterContextMenuKey;
static char kTCDownloadDestKey;

static NSURL *tcUniqueDownloadDestination(NSString *suggestedFilename) {
    NSFileManager *fm = [NSFileManager defaultManager];
    NSArray<NSURL *> *dirs = [fm URLsForDirectory:NSDownloadsDirectory inDomains:NSUserDomainMask];
    NSURL *downloadsDir = dirs.firstObject ?: [NSURL fileURLWithPath:[NSHomeDirectory() stringByAppendingPathComponent:@"Downloads"] isDirectory:YES];
    [fm createDirectoryAtURL:downloadsDir withIntermediateDirectories:YES attributes:nil error:nil];

    NSString *base = suggestedFilename.lastPathComponent ?: @"download";
    base = [[base componentsSeparatedByCharactersInSet:[NSCharacterSet characterSetWithCharactersInString:@"/:"]] componentsJoinedByString:@"_"];
    base = [[base componentsSeparatedByCharactersInSet:[NSCharacterSet controlCharacterSet]] componentsJoinedByString:@"_"];
    base = [base stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]];
    while ([base hasPrefix:@"."]) {
        base = [base substringFromIndex:1];
    }
    if (base.length == 0) {
        base = @"download";
    }

    NSString *ext = base.pathExtension;
    NSString *stem = ext.length > 0 ? [base stringByDeletingPathExtension] : base;
    if (stem.length == 0) {
        stem = @"download";
    }
    for (int i = 0; i < 10000; i++) {
        NSString *candidate = i == 0
            ? base
            : (ext.length > 0
                ? [NSString stringWithFormat:@"%@ (%d).%@", stem, i, ext]
                : [NSString stringWithFormat:@"%@ (%d)", stem, i]);
        NSURL *url = [downloadsDir URLByAppendingPathComponent:candidate];
        if (![fm fileExistsAtPath:url.path]) {
            return url;
        }
    }
    return [downloadsDir URLByAppendingPathComponent:[NSString stringWithFormat:@"%@-%@", [[NSUUID UUID] UUIDString], base]];
}

void tcNotifyDownloadFinished(const char *path) {
    if (path == NULL || path[0] == '\0') {
        return;
    }
    NSString *nsPath = [NSString stringWithUTF8String:path];
    if (nsPath == nil || nsPath.length == 0) {
        return;
    }
    void (^post)(void) = ^{
        [[NSDistributedNotificationCenter defaultCenter] postNotificationName:@"com.apple.DownloadFileFinished"
                                                                       object:nsPath
                                                                     userInfo:nil
                                                           deliverImmediately:YES];
    };
    if ([NSThread isMainThread]) {
        post();
    } else {
        dispatch_async(dispatch_get_main_queue(), post);
    }
}

static void (*gOrigWillOpenMenu)(id, SEL, NSMenu *, NSEvent *) = NULL;

static NSSet<NSString *> *tcAllowedContextMenuIdentifiers(void) {
    static NSSet<NSString *> *allowed = nil;
    static dispatch_once_t onceToken;
    dispatch_once(&onceToken, ^{
        allowed = [NSSet setWithObjects:
            @"WKMenuItemIdentifierCopy",
            @"WKMenuItemIdentifierCut",
            @"WKMenuItemIdentifierPaste",
            @"WKMenuItemIdentifierPasteAsPlainText",
            @"WKMenuItemIdentifierSelectAll",
            @"WKMenuItemIdentifierUndo",
            @"WKMenuItemIdentifierRedo",
            nil];
    });
    return allowed;
}

static BOOL tcIsAllowedContextMenuItem(NSMenuItem *item) {
    if (item.isSeparatorItem) {
        return YES;
    }
    NSString *identifier = item.identifier;
    if (identifier != nil && [tcAllowedContextMenuIdentifiers() containsObject:identifier]) {
        return YES;
    }
    SEL action = item.action;
    if (action != NULL) {
        if (action == @selector(copy:) ||
            action == @selector(cut:) ||
            action == @selector(paste:) ||
            action == @selector(pasteAsPlainText:) ||
            action == @selector(selectAll:) ||
            action == @selector(undo:) ||
            action == @selector(redo:)) {
            return YES;
        }
    }
    return NO;
}

static void tcTrimSeparators(NSMenu *menu) {
    while (menu.numberOfItems > 0 && menu.itemArray.firstObject.isSeparatorItem) {
        [menu removeItemAtIndex:0];
    }
    while (menu.numberOfItems > 0 && menu.itemArray.lastObject.isSeparatorItem) {
        [menu removeItemAtIndex:menu.numberOfItems - 1];
    }
    for (NSInteger i = menu.numberOfItems - 1; i > 0; i--) {
        if ([menu itemAtIndex:i].isSeparatorItem && [menu itemAtIndex:i - 1].isSeparatorItem) {
            [menu removeItemAtIndex:i];
        }
    }
}

static void tcSwizzledWillOpenMenu(id self, SEL _cmd, NSMenu *menu, NSEvent *event) {
    if (objc_getAssociatedObject(self, &kTCFilterContextMenuKey) != nil) {
        menu.allowsContextMenuPlugIns = NO;
        for (NSInteger i = menu.numberOfItems - 1; i >= 0; i--) {
            NSMenuItem *item = [menu itemAtIndex:i];
            if (!tcIsAllowedContextMenuItem(item)) {
                [menu removeItemAtIndex:i];
            }
        }
        tcTrimSeparators(menu);
    }
    if (gOrigWillOpenMenu != NULL) {
        gOrigWillOpenMenu(self, _cmd, menu, event);
    }
}

static void tcInstallContextMenuSwizzleOnce(void) {
    static dispatch_once_t onceToken;
    dispatch_once(&onceToken, ^{
        Class cls = [WKWebView class];
        SEL sel = @selector(willOpenMenu:withEvent:);
        Method method = class_getInstanceMethod(cls, sel);
        if (method != NULL) {
            gOrigWillOpenMenu = (void (*)(id, SEL, NSMenu *, NSEvent *))method_getImplementation(method);
            BOOL added = class_addMethod(cls, sel, (IMP)tcSwizzledWillOpenMenu, method_getTypeEncoding(method));
            if (!added) {
                method_setImplementation(method, (IMP)tcSwizzledWillOpenMenu);
            }
        }
    });
}

static WKWebView *tcFindWebViewInView(NSView *view) {
    if ([view isKindOfClass:[WKWebView class]]) {
        return (WKWebView *)view;
    }
    for (NSView *subview in view.subviews) {
        WKWebView *found = tcFindWebViewInView(subview);
        if (found != nil) {
            return found;
        }
    }
    return nil;
}

static WKWebView *tcLocateWebView(NSWindow *window) {
    if (window == nil) {
        return nil;
    }
    if ([window respondsToSelector:@selector(webView)]) {
        @try {
            id wv = [window valueForKey:@"webView"];
            if ([wv isKindOfClass:[WKWebView class]]) {
                return (WKWebView *)wv;
            }
        } @catch (NSException *exception) {
            (void)exception;
        }
    }
    return tcFindWebViewInView(window.contentView);
}

static BOOL tcIsExternalScheme(NSString *scheme) {
    return [scheme isEqualToString:@"http"] || [scheme isEqualToString:@"https"] || [scheme isEqualToString:@"mailto"];
}

static BOOL tcIsBlockedScheme(NSString *scheme) {
    return [scheme isEqualToString:@"javascript"] || [scheme isEqualToString:@"file"];
}

static BOOL tcIsInlineScheme(NSString *scheme) {
    return [scheme isEqualToString:@"about"] || [scheme isEqualToString:@"blob"] || [scheme isEqualToString:@"data"];
}

static int tcEffectivePort(NSURL *url) {
    if (url.port != nil) {
        return url.port.intValue;
    }
    NSString *scheme = url.scheme.lowercaseString;
    if ([scheme isEqualToString:@"https"]) {
        return 443;
    }
    if ([scheme isEqualToString:@"http"]) {
        return 80;
    }
    return 0;
}

void tcLayoutTrafficLights(void *nsWindowPtr) {
    NSWindow *window = (__bridge NSWindow *)nsWindowPtr;
    if (window == nil) {
        return;
    }
    NSWindowButton types[3] = {
        NSWindowCloseButton,
        NSWindowMiniaturizeButton,
        NSWindowZoomButton,
    };
    CGFloat xs[3] = {14.0, 34.0, 54.0};
    for (int i = 0; i < 3; i++) {
        NSButton *button = [window standardWindowButton:types[i]];
        NSView *superview = button.superview;
        if (button == nil || superview == nil) {
            continue;
        }
        CGFloat y = MAX(2.0, superview.bounds.size.height - 20.0 - button.frame.size.height / 2.0);
        [button setFrameOrigin:NSMakePoint(xs[i], y)];
    }
}

@interface TCWindowLayoutObserver : NSObject
@property (nonatomic, weak) NSWindow *window;
- (instancetype)initWithWindow:(NSWindow *)window;
@end

@implementation TCWindowLayoutObserver

- (instancetype)initWithWindow:(NSWindow *)window {
    self = [super init];
    if (self != nil) {
        _window = window;
        NSNotificationCenter *nc = [NSNotificationCenter defaultCenter];
        [nc addObserver:self selector:@selector(handleResize:) name:NSWindowDidResizeNotification object:window];
        [nc addObserver:self selector:@selector(handleResize:) name:NSWindowDidEndLiveResizeNotification object:window];
        [nc addObserver:self selector:@selector(handleExitFullScreen:) name:NSWindowDidExitFullScreenNotification object:window];
    }
    return self;
}

- (void)dealloc {
    [[NSNotificationCenter defaultCenter] removeObserver:self];
}

- (void)handleResize:(NSNotification *)note {
    (void)note;
    if (self.window != nil) {
        tcLayoutTrafficLights((__bridge void *)self.window);
    }
}

- (void)handleExitFullScreen:(NSNotification *)note {
    (void)note;
    NSWindow *window = self.window;
    if (window == nil) {
        return;
    }
    dispatch_async(dispatch_get_main_queue(), ^{
        tcLayoutTrafficLights((__bridge void *)window);
    });
}

@end

@interface TCWebViewDelegate : NSObject <WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate>
@property (nonatomic, weak) NSWindow *window;
@property (nonatomic, weak) id<WKNavigationDelegate> origNav;
@property (nonatomic, weak) id<WKUIDelegate> origUI;
@property (nonatomic, copy) NSString *appScheme;
@property (nonatomic, copy) NSString *appHost;
@property (nonatomic, assign) int appPort;
@end

@implementation TCWebViewDelegate

- (BOOL)isAppOrigin:(NSURL *)url {
    if (url == nil || self.appScheme.length == 0 || self.appHost.length == 0) {
        return NO;
    }
    NSString *scheme = url.scheme.lowercaseString ?: @"";
    NSString *host = url.host.lowercaseString ?: @"";
    int port = tcEffectivePort(url);
    return [scheme isEqualToString:self.appScheme] &&
           [host isEqualToString:self.appHost] &&
           port == self.appPort;
}

- (BOOL)respondsToSelector:(SEL)aSelector {
    if ([super respondsToSelector:aSelector]) {
        return YES;
    }
    if (self.origNav != nil && [self.origNav respondsToSelector:aSelector]) {
        return YES;
    }
    if (self.origUI != nil && [self.origUI respondsToSelector:aSelector]) {
        return YES;
    }
    return NO;
}

- (id)forwardingTargetForSelector:(SEL)aSelector {
    if (self.origNav != nil && [self.origNav respondsToSelector:aSelector]) {
        return self.origNav;
    }
    if (self.origUI != nil && [self.origUI respondsToSelector:aSelector]) {
        return self.origUI;
    }
    return [super forwardingTargetForSelector:aSelector];
}

// MARK: - WKNavigationDelegate

- (void)webView:(WKWebView *)webView
    decidePolicyForNavigationAction:(WKNavigationAction *)navigationAction
    decisionHandler:(void (^)(WKNavigationActionPolicy))decisionHandler {
    (void)webView;
    NSURL *url = navigationAction.request.URL;
    if (url == nil) {
        decisionHandler(WKNavigationActionPolicyCancel);
        return;
    }
    NSString *scheme = url.scheme.lowercaseString ?: @"";
    if (tcIsBlockedScheme(scheme)) {
        decisionHandler(WKNavigationActionPolicyCancel);
        return;
    }
    if (@available(macOS 11.3, *)) {
        if (navigationAction.shouldPerformDownload) {
            decisionHandler(WKNavigationActionPolicyDownload);
            return;
        }
    }
    if (navigationAction.navigationType == WKNavigationTypeLinkActivated || navigationAction.targetFrame == nil) {
        if (tcIsExternalScheme(scheme)) {
            if (![self isAppOrigin:url]) {
                [[NSWorkspace sharedWorkspace] openURL:url];
                decisionHandler(WKNavigationActionPolicyCancel);
                return;
            }
        } else if (!tcIsInlineScheme(scheme) && tcHandleNativeOpenURL((char *)url.absoluteString.UTF8String)) {
            decisionHandler(WKNavigationActionPolicyCancel);
            return;
        }
    }
    if (navigationAction.targetFrame != nil && !navigationAction.targetFrame.isMainFrame) {
        decisionHandler(WKNavigationActionPolicyAllow);
        return;
    }
    if (tcIsInlineScheme(scheme)) {
        decisionHandler(WKNavigationActionPolicyAllow);
        return;
    }
    if ([self isAppOrigin:url]) {
        decisionHandler(WKNavigationActionPolicyAllow);
        return;
    }
    if (tcIsExternalScheme(scheme)) {
        [[NSWorkspace sharedWorkspace] openURL:url];
        decisionHandler(WKNavigationActionPolicyCancel);
        return;
    }
    if (tcHandleNativeOpenURL((char *)url.absoluteString.UTF8String)) {
        decisionHandler(WKNavigationActionPolicyCancel);
        return;
    }
    decisionHandler(WKNavigationActionPolicyCancel);
}

- (void)webView:(WKWebView *)webView
    decidePolicyForNavigationResponse:(WKNavigationResponse *)navigationResponse
    decisionHandler:(void (^)(WKNavigationResponsePolicy))decisionHandler API_AVAILABLE(macos(11.3)) {
    (void)webView;
    BOOL isAttachment = NO;
    if ([navigationResponse.response isKindOfClass:[NSHTTPURLResponse class]]) {
        NSHTTPURLResponse *httpResp = (NSHTTPURLResponse *)navigationResponse.response;
        NSString *disposition = [httpResp valueForHTTPHeaderField:@"Content-Disposition"];
        if (disposition != nil) {
            NSString *trimmed = [[disposition stringByTrimmingCharactersInSet:[NSCharacterSet whitespaceAndNewlineCharacterSet]] lowercaseString];
            if ([trimmed hasPrefix:@"attachment"]) {
                isAttachment = YES;
            }
        }
    }
    if (isAttachment || !navigationResponse.canShowMIMEType) {
        decisionHandler(WKNavigationResponsePolicyDownload);
        return;
    }
    decisionHandler(WKNavigationResponsePolicyAllow);
}

- (void)webView:(WKWebView *)webView navigationAction:(WKNavigationAction *)navigationAction didBecomeDownload:(WKDownload *)download API_AVAILABLE(macos(11.3)) {
    (void)webView;
    (void)navigationAction;
    download.delegate = self;
}

- (void)webView:(WKWebView *)webView navigationResponse:(WKNavigationResponse *)navigationResponse didBecomeDownload:(WKDownload *)download API_AVAILABLE(macos(11.3)) {
    (void)webView;
    (void)navigationResponse;
    download.delegate = self;
}

// MARK: - WKDownloadDelegate

- (void)download:(WKDownload *)download
    decideDestinationUsingResponse:(NSURLResponse *)response
    suggestedFilename:(NSString *)suggestedFilename
    completionHandler:(void (^)(NSURL * _Nullable))completionHandler API_AVAILABLE(macos(11.3)) {
    NSString *name = suggestedFilename.length > 0 ? suggestedFilename : response.suggestedFilename;
    NSURL *dest = tcUniqueDownloadDestination(name);
    objc_setAssociatedObject(download, &kTCDownloadDestKey, dest, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    completionHandler(dest);
}

- (void)downloadDidFinish:(WKDownload *)download API_AVAILABLE(macos(11.3)) {
    NSURL *dest = objc_getAssociatedObject(download, &kTCDownloadDestKey);
    if (dest.path != nil) {
        tcNotifyDownloadFinished(dest.path.UTF8String);
    }
}

- (void)download:(WKDownload *)download didFailWithError:(NSError *)error resumeData:(NSData *)resumeData API_AVAILABLE(macos(11.3)) {
    (void)download;
    (void)resumeData;
    NSLog(@"[TShell] download failed: %@", error.localizedDescription);
}

- (void)webView:(WKWebView *)webView didStartProvisionalNavigation:(WKNavigation *)navigation {
    if (self.origNav != nil && [self.origNav respondsToSelector:_cmd]) {
        [self.origNav webView:webView didStartProvisionalNavigation:navigation];
    }
}

- (void)webView:(WKWebView *)webView didReceiveServerRedirectForProvisionalNavigation:(WKNavigation *)navigation {
    if (self.origNav != nil && [self.origNav respondsToSelector:_cmd]) {
        [self.origNav webView:webView didReceiveServerRedirectForProvisionalNavigation:navigation];
    }
}

- (void)webView:(WKWebView *)webView didCommitNavigation:(WKNavigation *)navigation {
    if (self.origNav != nil && [self.origNav respondsToSelector:_cmd]) {
        [self.origNav webView:webView didCommitNavigation:navigation];
    }
}

- (void)webView:(WKWebView *)webView didFinishNavigation:(WKNavigation *)navigation {
    if (self.origNav != nil && [self.origNav respondsToSelector:_cmd]) {
        [self.origNav webView:webView didFinishNavigation:navigation];
    }
}

- (void)webView:(WKWebView *)webView didFailProvisionalNavigation:(WKNavigation *)navigation withError:(NSError *)error {
    if (error != nil && error.code != NSURLErrorCancelled) {
        NSLog(@"[TShell] provisional navigation failed: %@ (%@ %ld)", error.localizedDescription, error.domain, (long)error.code);
    }
    if (self.origNav != nil && [self.origNav respondsToSelector:_cmd]) {
        [self.origNav webView:webView didFailProvisionalNavigation:navigation withError:error];
    }
}

- (void)webViewWebContentProcessDidTerminate:(WKWebView *)webView {
    if (self.origNav != nil && [self.origNav respondsToSelector:_cmd]) {
        [self.origNav webViewWebContentProcessDidTerminate:webView];
    }
}

// MARK: - WKUIDelegate

- (WKWebView *)webView:(WKWebView *)webView
    createWebViewWithConfiguration:(WKWebViewConfiguration *)configuration
    forNavigationAction:(WKNavigationAction *)navigationAction
    windowFeatures:(WKWindowFeatures *)windowFeatures {
    (void)webView;
    (void)configuration;
    (void)windowFeatures;
    NSURL *url = navigationAction.request.URL;
    if (url != nil) {
        NSString *scheme = url.scheme.lowercaseString ?: @"";
        if (tcIsExternalScheme(scheme)) {
            [[NSWorkspace sharedWorkspace] openURL:url];
        } else if (!tcIsBlockedScheme(scheme) && !tcIsInlineScheme(scheme)) {
            tcHandleNativeOpenURL((char *)url.absoluteString.UTF8String);
        }
    }
    return nil;
}

- (void)webView:(WKWebView *)webView
    runOpenPanelWithParameters:(WKOpenPanelParameters *)parameters
    initiatedByFrame:(WKFrameInfo *)frame
    completionHandler:(void (^)(NSArray<NSURL *> *))completionHandler {
    if (self.origUI != nil && [self.origUI respondsToSelector:_cmd]) {
        [self.origUI webView:webView runOpenPanelWithParameters:parameters initiatedByFrame:frame completionHandler:completionHandler];
        return;
    }
    NSOpenPanel *panel = [NSOpenPanel openPanel];
    panel.allowsMultipleSelection = parameters.allowsMultipleSelection;
    panel.canChooseDirectories = parameters.allowsDirectories;
    panel.canChooseFiles = YES;
    NSWindow *targetWindow = self.window ?: webView.window;
    if (targetWindow != nil) {
        [panel beginSheetModalForWindow:targetWindow completionHandler:^(NSModalResponse response) {
            completionHandler(response == NSModalResponseOK ? panel.URLs : nil);
        }];
    } else {
        NSModalResponse response = [panel runModal];
        completionHandler(response == NSModalResponseOK ? panel.URLs : nil);
    }
}

- (void)webView:(WKWebView *)webView
    requestMediaCapturePermissionForOrigin:(WKSecurityOrigin *)origin
    initiatedByFrame:(WKFrameInfo *)frame
    type:(WKMediaCaptureType)type
    decisionHandler:(void (^)(WKPermissionDecision))decisionHandler API_AVAILABLE(macos(12.0)) {
    if (self.origUI != nil && [self.origUI respondsToSelector:_cmd]) {
        [self.origUI webView:webView requestMediaCapturePermissionForOrigin:origin initiatedByFrame:frame type:type decisionHandler:decisionHandler];
        return;
    }
    decisionHandler(WKPermissionDecisionPrompt);
}

- (void)webView:(WKWebView *)webView
    runJavaScriptAlertPanelWithMessage:(NSString *)message
    initiatedByFrame:(WKFrameInfo *)frame
    completionHandler:(void (^)(void))completionHandler {
    (void)frame;
    NSAlert *alert = [[NSAlert alloc] init];
    alert.messageText = message ?: @"";
    [alert addButtonWithTitle:@"OK"];
    NSWindow *targetWindow = self.window ?: webView.window;
    if (targetWindow != nil) {
        [alert beginSheetModalForWindow:targetWindow completionHandler:^(NSModalResponse returnCode) {
            (void)returnCode;
            completionHandler();
        }];
    } else {
        [alert runModal];
        completionHandler();
    }
}

- (void)webView:(WKWebView *)webView
    runJavaScriptConfirmPanelWithMessage:(NSString *)message
    initiatedByFrame:(WKFrameInfo *)frame
    completionHandler:(void (^)(BOOL))completionHandler {
    (void)frame;
    NSAlert *alert = [[NSAlert alloc] init];
    alert.messageText = message ?: @"";
    [alert addButtonWithTitle:@"OK"];
    [alert addButtonWithTitle:@"Cancel"];
    NSWindow *targetWindow = self.window ?: webView.window;
    if (targetWindow != nil) {
        [alert beginSheetModalForWindow:targetWindow completionHandler:^(NSModalResponse returnCode) {
            completionHandler(returnCode == NSAlertFirstButtonReturn);
        }];
    } else {
        NSModalResponse returnCode = [alert runModal];
        completionHandler(returnCode == NSAlertFirstButtonReturn);
    }
}

- (void)webView:(WKWebView *)webView
    runJavaScriptTextInputPanelWithPrompt:(NSString *)prompt
    defaultText:(NSString *)defaultText
    initiatedByFrame:(WKFrameInfo *)frame
    completionHandler:(void (^)(NSString *))completionHandler {
    (void)frame;
    NSAlert *alert = [[NSAlert alloc] init];
    alert.messageText = prompt ?: @"";
    NSTextField *field = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 260, 24)];
    field.stringValue = defaultText ?: @"";
    alert.accessoryView = field;
    [alert addButtonWithTitle:@"OK"];
    [alert addButtonWithTitle:@"Cancel"];
    NSWindow *targetWindow = self.window ?: webView.window;
    if (targetWindow != nil) {
        [alert beginSheetModalForWindow:targetWindow completionHandler:^(NSModalResponse returnCode) {
            completionHandler(returnCode == NSAlertFirstButtonReturn ? field.stringValue : nil);
        }];
    } else {
        NSModalResponse returnCode = [alert runModal];
        completionHandler(returnCode == NSAlertFirstButtonReturn ? field.stringValue : nil);
    }
}

@end

void tcConfigureNativeWindow(
    void *nsWindowPtr,
    const char *bootstrapJS,
    const char *appScheme,
    const char *appHost,
    int appPort,
    const char *frameAutosaveName,
    bool keepAliveOnClose
) {
    NSWindow *window = (__bridge NSWindow *)nsWindowPtr;
    if (window == nil) {
        return;
    }

    window.styleMask |= NSWindowStyleMaskFullSizeContentView;
    window.titlebarAppearsTransparent = YES;
    window.titleVisibility = NSWindowTitleHidden;
    if (@available(macOS 11.0, *)) {
        window.titlebarSeparatorStyle = NSTitlebarSeparatorStyleNone;
    }
    window.releasedWhenClosed = keepAliveOnClose ? NO : YES;

    BOOL restored = NO;
    if (frameAutosaveName != NULL && frameAutosaveName[0] != '\0') {
        NSString *saveName = [NSString stringWithUTF8String:frameAutosaveName];
        if (saveName != nil && saveName.length > 0) {
            restored = [window setFrameUsingName:saveName];
            [window setFrameAutosaveName:saveName];
        }
    }
    if (!restored) {
        [window center];
    }

    tcLayoutTrafficLights(nsWindowPtr);
    TCWindowLayoutObserver *observer = [[TCWindowLayoutObserver alloc] initWithWindow:window];
    objc_setAssociatedObject(window, &kTCLayoutObserverKey, observer, OBJC_ASSOCIATION_RETAIN_NONATOMIC);

    WKWebView *webView = tcLocateWebView(window);
    if (webView == nil) {
        return;
    }

    if (bootstrapJS != NULL && bootstrapJS[0] != '\0') {
        NSString *source = [NSString stringWithUTF8String:bootstrapJS];
        if (source != nil) {
            WKUserScript *script = [[WKUserScript alloc] initWithSource:source
                                                          injectionTime:WKUserScriptInjectionTimeAtDocumentStart
                                                       forMainFrameOnly:YES];
            [webView.configuration.userContentController addUserScript:script];
        }
    }

    if (@available(macOS 13.3, *)) {
        webView.inspectable = YES;
    }

    tcInstallContextMenuSwizzleOnce();
    objc_setAssociatedObject(webView, &kTCFilterContextMenuKey, @YES, OBJC_ASSOCIATION_RETAIN_NONATOMIC);

    TCWebViewDelegate *proxy = [[TCWebViewDelegate alloc] init];
    proxy.window = window;
    proxy.origNav = webView.navigationDelegate;
    proxy.origUI = webView.UIDelegate;
    proxy.appScheme = appScheme != NULL ? [[NSString stringWithUTF8String:appScheme] lowercaseString] : @"http";
    proxy.appHost = appHost != NULL ? [[NSString stringWithUTF8String:appHost] lowercaseString] : @"127.0.0.1";
    proxy.appPort = appPort;
    objc_setAssociatedObject(webView, &kTCProxyKey, proxy, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    webView.navigationDelegate = proxy;
    webView.UIDelegate = proxy;
}

void tcStartWindowDrag(void *nsWindowPtr) {
    NSWindow *window = (__bridge NSWindow *)nsWindowPtr;
    if (window == nil) {
        return;
    }
    if ((window.styleMask & NSWindowStyleMaskFullScreen) != 0) {
        return;
    }
    if (([NSEvent pressedMouseButtons] & 1) == 0) {
        return;
    }
    NSEvent *event = [NSApp currentEvent];
    if (event == nil || (event.type != NSEventTypeLeftMouseDown && event.type != NSEventTypeLeftMouseDragged)) {
        id delegate = window.delegate;
        if (delegate != nil) {
            @try {
                id saved = [delegate valueForKey:@"leftMouseEvent"];
                if ([saved isKindOfClass:[NSEvent class]]) {
                    event = (NSEvent *)saved;
                }
            } @catch (NSException *exception) {
                (void)exception;
            }
        }
    }
    if (event == nil) {
        return;
    }
    [window performWindowDragWithEvent:event];
}

bool tcOpenExternalURL(const char *urlStr) {
    if (urlStr == NULL || urlStr[0] == '\0') {
        return false;
    }
    NSString *raw = [NSString stringWithUTF8String:urlStr];
    if (raw == nil) {
        return false;
    }
    NSURL *url = [NSURL URLWithString:raw];
    if (url == nil) {
        return false;
    }
    NSString *scheme = url.scheme.lowercaseString ?: @"";
    if (!tcIsExternalScheme(scheme)) {
        return false;
    }
    __block BOOL opened = NO;
    void (^openBlock)(void) = ^{
        opened = [[NSWorkspace sharedWorkspace] openURL:url];
    };
    if ([NSThread isMainThread]) {
        openBlock();
    } else {
        dispatch_sync(dispatch_get_main_queue(), openBlock);
    }
    return opened;
}

void tcActivateApp(void) {
    void (^block)(void) = ^{
        [NSApp activateIgnoringOtherApps:YES];
    };
    if ([NSThread isMainThread]) {
        block();
    } else {
        dispatch_async(dispatch_get_main_queue(), block);
    }
}

bool tcConfigureWebViewHostProxy(const char *proxyHost, const char *proxyPort, const char *matchDomain) {
    if (proxyHost == NULL || proxyPort == NULL || matchDomain == NULL ||
        proxyHost[0] == '\0' || proxyPort[0] == '\0' || matchDomain[0] == '\0') {
        return false;
    }
    if (@available(macOS 14.0, *)) {
        nw_endpoint_t ep = nw_endpoint_create_host(proxyHost, proxyPort);
        if (ep == nil) {
            return false;
        }
        nw_proxy_config_t cfg = nw_proxy_config_create_http_connect(ep, NULL);
        if (cfg == nil) {
            return false;
        }
        nw_proxy_config_add_match_domain(cfg, matchDomain);
        nw_proxy_config_set_failover_allowed(cfg, false);
        [WKWebsiteDataStore defaultDataStore].proxyConfigurations = @[cfg];
        return true;
    }
    return false;
}

char *tcBundleInfoString(const char *key) {
    if (key == NULL || key[0] == '\0') {
        return NULL;
    }
    NSString *nsKey = [NSString stringWithUTF8String:key];
    if (nsKey == nil) {
        return NULL;
    }
    id value = [[NSBundle mainBundle] objectForInfoDictionaryKey:nsKey];
    if (![value isKindOfClass:[NSString class]]) {
        return NULL;
    }
    const char *utf8 = [(NSString *)value UTF8String];
    if (utf8 == NULL) {
        return NULL;
    }
    return strdup(utf8);
}

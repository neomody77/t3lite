#ifndef TSHELL_NATIVE_DARWIN_H
#define TSHELL_NATIVE_DARWIN_H

#include <stdbool.h>

void tcConfigureNativeWindow(
    void *nsWindow,
    const char *bootstrapJS,
    const char *appScheme,
    const char *appHost,
    int appPort,
    const char *frameAutosaveName,
    bool keepAliveOnClose
);
void tcLayoutTrafficLights(void *nsWindow);
void tcStartWindowDrag(void *nsWindow);
bool tcOpenExternalURL(const char *urlStr);
void tcActivateApp(void);
bool tcConfigureWebViewHostProxy(const char *proxyHost, const char *proxyPort, const char *matchDomain);
void tcNotifyDownloadFinished(const char *path);
char *tcBundleInfoString(const char *key);

extern bool tcHandleNativeOpenURL(char *urlStr);

#endif

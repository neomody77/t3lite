//go:build darwin

package tshell

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=14.0
#cgo LDFLAGS: -framework Cocoa -framework WebKit -framework Network -mmacosx-version-min=14.0
#include <stdlib.h>
#include "native_darwin.h"
*/
import "C"

import (
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unsafe"
)

var (
	nativeOpenURLMu      sync.RWMutex
	nativeOpenURLCanDeal func(string) bool
	nativeOpenURLHandler func(string)
)

func setNativeOpenURLHooks(canHandle func(string) bool, handler func(string)) {
	nativeOpenURLMu.Lock()
	nativeOpenURLCanDeal = canHandle
	nativeOpenURLHandler = handler
	nativeOpenURLMu.Unlock()
}

//export tcHandleNativeOpenURL
func tcHandleNativeOpenURL(urlC *C.char) C.bool {
	if urlC == nil {
		return C.bool(false)
	}
	raw := C.GoString(urlC)
	nativeOpenURLMu.RLock()
	canHandle := nativeOpenURLCanDeal
	handler := nativeOpenURLHandler
	nativeOpenURLMu.RUnlock()
	if canHandle == nil || handler == nil || !canHandle(raw) {
		return C.bool(false)
	}
	go handler(raw)
	return C.bool(true)
}

func configureNativeWindow(nsWindow unsafe.Pointer, bootstrapJS, appOrigin, frameAutosaveName string, keepAliveOnClose bool) {
	if nsWindow == nil {
		return
	}
	scheme := "http"
	host := "127.0.0.1"
	port := 80
	if parsed, err := url.Parse(appOrigin); err == nil {
		if parsed.Scheme != "" {
			scheme = strings.ToLower(parsed.Scheme)
		}
		if parsed.Hostname() != "" {
			host = strings.ToLower(parsed.Hostname())
		}
		if p := parsed.Port(); p != "" {
			if n, err := strconv.Atoi(p); err == nil {
				port = n
			}
		} else if scheme == "https" {
			port = 443
		}
	}
	cJS := C.CString(bootstrapJS)
	defer C.free(unsafe.Pointer(cJS))
	cScheme := C.CString(scheme)
	defer C.free(unsafe.Pointer(cScheme))
	cHost := C.CString(host)
	defer C.free(unsafe.Pointer(cHost))
	cFrame := C.CString(frameAutosaveName)
	defer C.free(unsafe.Pointer(cFrame))
	C.tcConfigureNativeWindow(nsWindow, cJS, cScheme, cHost, C.int(port), cFrame, C.bool(keepAliveOnClose))
}

func layoutTrafficLights(nsWindow unsafe.Pointer) {
	if nsWindow != nil {
		C.tcLayoutTrafficLights(nsWindow)
	}
}

func startWindowDragNative(nsWindow unsafe.Pointer) {
	if nsWindow != nil {
		C.tcStartWindowDrag(nsWindow)
	}
}

func openExternalURLNative(rawURL string) bool {
	cURL := C.CString(rawURL)
	defer C.free(unsafe.Pointer(cURL))
	return bool(C.tcOpenExternalURL(cURL))
}

func activateAppNative() {
	C.tcActivateApp()
}

func configureWebViewHostProxy(proxyHost string, proxyPort int, matchDomain string) bool {
	if proxyHost == "" || proxyPort <= 0 || matchDomain == "" {
		return false
	}
	cHost := C.CString(proxyHost)
	defer C.free(unsafe.Pointer(cHost))
	cPort := C.CString(strconv.Itoa(proxyPort))
	defer C.free(unsafe.Pointer(cPort))
	cDomain := C.CString(matchDomain)
	defer C.free(unsafe.Pointer(cDomain))
	return bool(C.tcConfigureWebViewHostProxy(cHost, cPort, cDomain))
}

func BundleInfoString(key string) string {
	cKey := C.CString(key)
	defer C.free(unsafe.Pointer(cKey))
	val := C.tcBundleInfoString(cKey)
	if val == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(val))
	return C.GoString(val)
}

func notifyDownloadFinishedNative(path string) {
	if path == "" {
		return
	}
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))
	C.tcNotifyDownloadFinished(cPath)
}

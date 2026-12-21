package system

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

var additionalMethods = []string{
	"server.getTraceDiagnostics", "server.getUsageSummary", "server.refreshUsageRates", "server.reclaimDatabaseSpace", "server.checkOtlpEndpoint", "server.checkSecretSource", "server.discoverSourceControl", "server.getNpmRelease", "server.prepareTriage",
	"server.searchAcpRegistry", "server.prepareAcpRegistryAgent", "server.uninstallAcpRegistryManagedBinary", "server.acceptAcpRegistryUrlAuth", "server.listAcpRegistrySessions", "server.importAcpRegistrySession", "server.deleteAcpRegistrySession", "server.listAcpRegistryProviders", "server.setAcpRegistryProvider", "server.disableAcpRegistryProvider", "server.logoutAcpRegistry",
	"server.signalProcess", "server.updateProvider", "server.updateServer", "server.commitDesktopUpdate", "server.updateServerWithProgress",
}

func (s *Service) dispatchAdditional(ctx context.Context, method string, p Object) (any, bool, error) {
	switch method {
	case "server.getTraceDiagnostics":
		return s.traceDiagnostics(ctx), true, nil
	case "server.getUsageSummary":
		v, e := s.usageSummary(ctx, p)
		return v, true, e
	case "server.refreshUsageRates":
		return s.refreshRates(ctx), true, nil
	case "server.reclaimDatabaseSpace":
		path := filepath.Join(s.config.BaseDir, "userdata", "go-state.sqlite")
		if s.config.ReclaimDatabase == nil {
			return nil, true, tagged("DatabaseReclaimError", "reason", "Stop T3Lite on this machine, then run: sqlite3 "+strconv.Quote(path)+" 'VACUUM;'")
		}
		if e := s.config.ReclaimDatabase(ctx, path); e != nil {
			return nil, true, tagged("DatabaseReclaimError", "reason", e.Error())
		}
		return nil, true, nil
	case "server.checkOtlpEndpoint":
		return s.checkOTLP(ctx, p), true, nil
	case "server.checkSecretSource":
		source := obj(p["source"])
		resolved := false
		var e error
		if s.config.CheckSecret != nil {
			resolved, e = s.config.CheckSecret(ctx, copyObject(source))
		}
		if resolved && e == nil {
			return Object{"_tag": "Resolved"}, true, nil
		}
		return Object{"_tag": "Failed", "detail": fmt.Sprintf("Could not read this secret from %q. Check the provider's settings and that its store is unlocked.", text(source["provider"]))}, true, nil
	case "server.discoverSourceControl":
		return s.discoverSourceControl(ctx), true, nil
	case "server.getNpmRelease":
		v, e := s.npmRelease(ctx, p)
		return v, true, e
	case "server.prepareTriage":
		v, e := s.prepareTriage(ctx, p)
		return v, true, e
	case "server.searchAcpRegistry":
		v, e := s.searchRegistry(ctx, p)
		return v, true, e
	case "server.acceptAcpRegistryUrlAuth":
		if s.config.Operations != nil {
			v, e := s.config.Operations(ctx, method, p)
			return v, true, e
		}
		return Object{"accepted": false}, true, nil
	case "server.prepareAcpRegistryAgent":
		if s.config.Operations != nil {
			v, e := s.config.Operations(ctx, method, p)
			return v, true, e
		}
		v, e := s.prepareManagedAgent(ctx, p)
		return v, true, e
	case "server.uninstallAcpRegistryManagedBinary":
		if s.config.Operations != nil {
			v, e := s.config.Operations(ctx, method, p)
			return v, true, e
		}
		v, e := s.uninstallManagedAgent(ctx, p)
		return v, true, e
	case "server.listAcpRegistrySessions", "server.importAcpRegistrySession", "server.deleteAcpRegistrySession", "server.listAcpRegistryProviders", "server.setAcpRegistryProvider", "server.disableAcpRegistryProvider", "server.logoutAcpRegistry":
		if s.config.Operations != nil {
			v, e := s.config.Operations(ctx, method, p)
			return v, true, e
		}
		reason := "runner_unavailable"
		if method == "server.importAcpRegistrySession" {
			reason = "session_import_failed"
		}
		return nil, true, registryError(reason, "The Go host has no native ACP session/managed installation operation connected for "+method+".")
	case "server.signalProcess":
		pid := int(number(p["pid"]))
		start := int64(number(p["startTimeMs"]))
		signal := text(p["signal"])
		signaled := false
		message := none()
		if pid <= 0 || start < 0 || (signal != "SIGINT" && signal != "SIGKILL") {
			message = some("Invalid process identity or signal.")
		} else if pid == os.Getpid() {
			message = some("The server process cannot be signaled from process diagnostics.")
		} else if s.config.SignalOwnedProcess == nil {
			message = some("This process is not registered as owned by this Go server.")
		} else {
			var e error
			signaled, e = s.config.SignalOwnedProcess(ctx, pid, start, signal)
			if e != nil {
				message = some(e.Error())
			}
			if !signaled && e == nil {
				message = some("The registered process identity is no longer active.")
			}
		}
		return Object{"pid": pid, "signal": signal, "signaled": signaled, "message": message}, true, nil
	case "server.updateProvider":
		if s.config.Operations != nil {
			v, e := s.config.Operations(ctx, method, p)
			return v, true, e
		}
		return nil, true, &Error{Object{"_tag": "ServerProviderUpdateError", "provider": p["provider"], "reason": "No managed provider maintenance operation is connected to this Go host."}}
	case "server.updateServer", "server.commitDesktopUpdate":
		if (s.config.InstallationKind == "desktop-managed" || (s.config.InstallationKind == "boot-service" && method != "server.commitDesktopUpdate")) && s.config.Operations != nil {
			v, e := s.config.Operations(ctx, method, p)
			return v, true, e
		}
		if method == "server.commitDesktopUpdate" {
			return nil, true, tagged("ServerSelfUpdateError", "reason", "This server cannot commit a desktop app update.")
		}
		return nil, true, s.updateUnavailable()
	}
	return nil, false, nil
}
func (s *Service) updateUnavailable() error {
	reason := "Remote updates require the T3Lite background service. Run `t3 service install` on the server machine."
	switch s.config.InstallationKind {
	case "desktop-managed":
		reason = "This server is managed by the T3Lite desktop app on its machine; update the desktop app to update it."
	case "boot-service":
		reason = "The Go host's background service update handoff is not connected."
	}
	return tagged("ServerSelfUpdateError", "reason", reason)
}
func registryError(reason, message string) error {
	return &Error{Object{"_tag": "AcpRegistryOperationError", "reason": reason, "message": message}}
}
func isMissingExecutable(e error) bool {
	return errors.Is(e, exec.ErrNotFound) || errors.Is(e, os.ErrNotExist)
}
func (s *Service) httpClient() *http.Client {
	c := &http.Client{}
	if s.config.HTTPClient != nil {
		*c = *s.config.HTTPClient
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}
func withinBase(base, path string) bool {
	rel, e := filepath.Rel(base, path)
	return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

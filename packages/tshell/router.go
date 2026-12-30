package tshell

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

type DeepLinkKind string

const (
	DeepLinkLauncher  DeepLinkKind = "launcher"
	DeepLinkInstall   DeepLinkKind = "install"
	DeepLinkApp       DeepLinkKind = "app"
	DeepLinkAmbiguous DeepLinkKind = "ambiguous"
	DeepLinkNotFound  DeepLinkKind = "not_found"
)

type DeepLinkResolution struct {
	Kind        DeepLinkKind
	RawURL      string
	ManifestURL string
	TargetApp   AppManifest
	EmitURL     string
	NavigateRel string
	Candidates  []AppManifest
	Action      string
	Error       string
}

func schemeMatchesApp(app AppManifest, scheme string) bool {
	s := strings.ToLower(strings.TrimSpace(scheme))
	if s == "" || reservedSchemes[s] {
		return false
	}
	for _, regScheme := range app.Schemes {
		if s == regScheme {
			return true
		}
		if (regScheme == "t3lite" || regScheme == "t3code") && strings.HasPrefix(s, regScheme) {
			return true
		}
	}
	return false
}

func isSafeRelativePath(raw string) bool {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return false
	}
	if strings.Contains(raw, "\\") {
		return false
	}
	return !strings.ContainsFunc(raw, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	})
}

func buildSafeRelativeURL(subpath, rawQuery, fragment string) string {
	var path string
	if subpath == "" {
		path = "/"
	} else {
		if strings.HasPrefix(subpath, "/") {
			return ""
		}
		path = "/" + subpath
	}
	if !isSafeRelativePath(path) {
		return ""
	}
	u := &url.URL{
		Path:     path,
		RawQuery: rawQuery,
		Fragment: fragment,
	}
	result := u.String()
	if !isSafeRelativePath(result) {
		return ""
	}
	return result
}

func formatCanonicalAppDeepLink(appID, subpath, rawQuery, fragment string) string {
	path := "/" + appID
	if subpath != "" {
		path += "/" + strings.TrimPrefix(subpath, "/")
	}
	u := &url.URL{
		Scheme:   ShellURLScheme,
		Host:     "app",
		Path:     path,
		RawQuery: rawQuery,
		Fragment: fragment,
	}
	return u.String()
}

func rewriteTShellInnerForApp(app AppManifest, innerURL *url.URL) string {
	innerHost := strings.ToLower(strings.TrimSpace(innerURL.Host))
	innerSubpath := strings.TrimPrefix(innerURL.Path, "/")
	if innerHost == "app" || innerHost == "open" {
		return innerURL.String()
	}
	if len(app.Schemes) > 0 {
		out := &url.URL{
			Scheme:   app.Schemes[0],
			Host:     innerHost,
			RawQuery: innerURL.RawQuery,
			Fragment: innerURL.Fragment,
		}
		if innerSubpath != "" {
			out.Path = "/" + innerSubpath
		}
		return out.String()
	}
	subpath := innerHost
	if innerSubpath != "" {
		subpath += "/" + innerSubpath
	}
	return formatCanonicalAppDeepLink(app.ID, subpath, innerURL.RawQuery, innerURL.Fragment)
}

func buildAppDelivery(app AppManifest, rawURL, subpath, rawQuery, fragment string) DeepLinkResolution {
	res := DeepLinkResolution{
		Kind:      DeepLinkApp,
		RawURL:    rawURL,
		TargetApp: app.Clone(),
	}
	canOpenURL := app.HasPermission(PermShellOpenURL)

	if subpath == "" {
		parsedQuery, _ := url.ParseQuery(rawQuery)
		if fragment == "" && len(parsedQuery) == 1 {
			if inner := strings.TrimSpace(parsedQuery.Get("url")); inner != "" {
				if innerURL, err := url.Parse(inner); err == nil && innerURL.Scheme != "" {
					innerScheme := strings.ToLower(innerURL.Scheme)
					if canOpenURL {
						if schemeMatchesApp(app, innerScheme) {
							res.EmitURL = inner
							return res
						}
						if innerScheme == ShellURLScheme {
							res.EmitURL = rewriteTShellInnerForApp(app, innerURL)
							return res
						}
					}
				} else if !canOpenURL && isSafeRelativePath(inner) {
					res.NavigateRel = inner
					return res
				}
			}
		}

		if rawQuery == "" && fragment == "" {
			return res
		}
		if canOpenURL && len(app.Schemes) == 0 {
			res.EmitURL = formatCanonicalAppDeepLink(app.ID, "", rawQuery, fragment)
			return res
		}
		if !canOpenURL {
			res.NavigateRel = buildSafeRelativeURL("", rawQuery, fragment)
		}
		return res
	}

	if canOpenURL {
		if len(app.Schemes) > 0 {
			firstSeg, restPath, hasRest := strings.Cut(strings.TrimPrefix(subpath, "/"), "/")
			if firstSeg != "" {
				translated := &url.URL{
					Scheme:   app.Schemes[0],
					Host:     firstSeg,
					RawQuery: rawQuery,
					Fragment: fragment,
				}
				if hasRest && restPath != "" {
					translated.Path = "/" + restPath
				}
				res.EmitURL = translated.String()
				return res
			}
		}
		res.EmitURL = formatCanonicalAppDeepLink(app.ID, subpath, rawQuery, fragment)
		return res
	}

	res.NavigateRel = buildSafeRelativeURL(subpath, rawQuery, fragment)
	return res
}

func isTailcatPairingApp(app AppManifest) bool {
	if !app.HasPermission(PermShellOpenURL) {
		return false
	}
	return app.LegacyT3Bridge ||
		slices.Contains(app.Schemes, "t3lite") ||
		slices.Contains(app.Schemes, "t3code") ||
		app.HasPermission(PermTailcat)
}

func (r *Registry) findShorthandCandidates(host string) []AppManifest {
	target := strings.ToLower(strings.TrimSpace(host))
	r.mu.RLock()
	defer r.mu.RUnlock()

	var candidates []AppManifest
	for _, app := range r.apps {
		if !app.HasPermission(PermShellOpenURL) {
			continue
		}
		if target == "tailcat" || target == "pair" {
			if isTailcatPairingApp(app) {
				candidates = append(candidates, app.Clone())
			}
			continue
		}
		if schemeMatchesApp(app, target) {
			candidates = append(candidates, app.Clone())
		}
	}
	return candidates
}

func (r *Registry) ResolveDeepLink(rawURL string) (DeepLinkResolution, bool) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return DeepLinkResolution{}, false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" {
		return DeepLinkResolution{}, false
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != ShellURLScheme {
		app, ok := r.FindByScheme(trimmed)
		if !ok {
			return DeepLinkResolution{}, false
		}
		res := DeepLinkResolution{
			Kind:      DeepLinkApp,
			RawURL:    trimmed,
			TargetApp: app,
		}
		if app.HasPermission(PermShellOpenURL) {
			res.EmitURL = trimmed
		}
		return res, true
	}

	host := strings.ToLower(strings.TrimSpace(u.Host))
	switch host {
	case "launcher":
		return DeepLinkResolution{Kind: DeepLinkLauncher, RawURL: trimmed}, true
	case "install":
		return DeepLinkResolution{
			Kind:        DeepLinkInstall,
			RawURL:      trimmed,
			ManifestURL: strings.TrimSpace(u.Query().Get("manifest")),
		}, true
	case "app", "open":
		rest := strings.TrimPrefix(u.Path, "/")
		appID, subpath, _ := strings.Cut(rest, "/")
		appID = strings.ToLower(strings.TrimSpace(appID))
		targetApp, ok := r.Get(appID)
		if appID == "" || !ok {
			return DeepLinkResolution{
				Kind:   DeepLinkNotFound,
				RawURL: trimmed,
				Action: host,
				Error:  fmt.Sprintf("Mini-app %q is not installed.", appID),
			}, true
		}
		return buildAppDelivery(targetApp, trimmed, subpath, u.RawQuery, u.Fragment), true
	}

	if host != "" {
		if targetApp, ok := r.Get(host); ok {
			subpath := strings.TrimPrefix(u.Path, "/")
			return buildAppDelivery(targetApp, trimmed, subpath, u.RawQuery, u.Fragment), true
		}
	}

	actionSubpath := host
	if rest := strings.TrimPrefix(u.Path, "/"); rest != "" {
		actionSubpath += "/" + rest
	}
	candidates := r.findShorthandCandidates(host)
	switch len(candidates) {
	case 0:
		return DeepLinkResolution{
			Kind:   DeepLinkNotFound,
			RawURL: trimmed,
			Action: host,
			Error:  fmt.Sprintf("No installed mini-app handles %q.", "tshell://"+host),
		}, true
	case 1:
		return buildAppDelivery(candidates[0], trimmed, actionSubpath, u.RawQuery, u.Fragment), true
	default:
		return DeepLinkResolution{
			Kind:       DeepLinkAmbiguous,
			RawURL:     trimmed,
			Action:     actionSubpath,
			Candidates: candidates,
		}, true
	}
}

func (r *Registry) ResolveDeepLinkForApp(rawURL, appID string) (DeepLinkResolution, error) {
	trimmed := strings.TrimSpace(rawURL)
	targetApp, ok := r.Get(appID)
	if !ok {
		return DeepLinkResolution{}, fmt.Errorf("app not found: %q", appID)
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" {
		return DeepLinkResolution{}, fmt.Errorf("invalid deep link URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != ShellURLScheme {
		res := DeepLinkResolution{
			Kind:      DeepLinkApp,
			RawURL:    trimmed,
			TargetApp: targetApp,
		}
		if targetApp.HasPermission(PermShellOpenURL) {
			res.EmitURL = trimmed
		}
		return res, nil
	}

	host := strings.ToLower(strings.TrimSpace(u.Host))
	var subpath string
	switch host {
	case "app", "open":
		_, subpath, _ = strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	default:
		if host == targetApp.ID {
			subpath = strings.TrimPrefix(u.Path, "/")
		} else {
			subpath = host
			if rest := strings.TrimPrefix(u.Path, "/"); rest != "" {
				subpath += "/" + rest
			}
		}
	}
	return buildAppDelivery(targetApp, trimmed, subpath, u.RawQuery, u.Fragment), nil
}

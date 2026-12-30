package tshell

import (
	"net/url"
	"strings"
	"testing"
)

func TestReservedShellRouteAppIDs(t *testing.T) {
	for _, reserved := range []string{"launcher", "__launcher", "install", "app", "open"} {
		if _, err := NormalizeAppID(reserved); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("NormalizeAppID(%q): expected reserved error, got %v", reserved, err)
		}
	}
}

func TestResolveDeepLinkSingleAndMultiApp(t *testing.T) {
	dir := t.TempDir()
	reg, err := OpenRegistry(dir, []AppManifest{testT3Builtin()}, "")
	if err != nil {
		t.Fatal(err)
	}

	notes, err := reg.Upsert(AppManifest{
		ID:          "notes",
		Name:        "Notes",
		EntryType:   EntryTypeURL,
		URL:         "https://notes.example.com",
		Permissions: []Permission{PermShellOpenExternal, PermShellOpenURL, PermShellWindow},
	})
	if err != nil {
		t.Fatal(err)
	}
	grafana, err := reg.Upsert(AppManifest{
		ID:          "grafana",
		Name:        "Grafana",
		EntryType:   EntryTypeURL,
		URL:         "https://grafana.example.com",
		Permissions: DefaultUserPermissions(),
	})
	if err != nil {
		t.Fatal(err)
	}

	rawQuery := "v=1&address=tcCaseSensitiveAbC%2B%2F%3D&port=3773&environmentId=env-1&pairingCode=SECRET1"
	shorthandTailcat := "tshell://tailcat?" + rawQuery

	// Tier 1: shell control routes.
	res, ok := reg.ResolveDeepLink("tshell://launcher")
	if !ok || res.Kind != DeepLinkLauncher {
		t.Fatalf("launcher route: ok=%v res=%+v", ok, res)
	}
	res, ok = reg.ResolveDeepLink("tshell://install?manifest=" + url.QueryEscape("https://example.com/app.json"))
	if !ok || res.Kind != DeepLinkInstall || res.ManifestURL != "https://example.com/app.json" {
		t.Fatalf("install route: ok=%v res=%+v", ok, res)
	}

	// Tier 3 (single matching app): shorthand translates to primary scheme preserving RawQuery verbatim.
	res, ok = reg.ResolveDeepLink(shorthandTailcat)
	if !ok || res.Kind != DeepLinkApp || res.TargetApp.ID != "t3lite" {
		t.Fatalf("single-app shorthand: ok=%v res=%+v", ok, res)
	}
	wantEmit := "t3lite://tailcat?" + rawQuery
	if res.EmitURL != wantEmit || res.NavigateRel != "" {
		t.Fatalf("expected EmitURL=%q NavigateRel=\"\", got EmitURL=%q NavigateRel=%q", wantEmit, res.EmitURL, res.NavigateRel)
	}

	// Tier 2: explicit app/open/direct-host routes.
	for _, explicit := range []string{
		"tshell://app/t3lite/tailcat?" + rawQuery,
		"tshell://open/t3lite/tailcat?" + rawQuery,
		"tshell://t3lite/tailcat?" + rawQuery,
	} {
		res, ok = reg.ResolveDeepLink(explicit)
		if !ok || res.Kind != DeepLinkApp || res.TargetApp.ID != "t3lite" || res.EmitURL != wantEmit {
			t.Fatalf("explicit %q: ok=%v res=%+v wantEmit=%q", explicit, ok, res, wantEmit)
		}
	}

	// Explicit wrapped ?url= inner link rewrites tshell:// inner URLs for scheme-bearing apps.
	wrapped := "tshell://app/t3lite?url=" + url.QueryEscape(shorthandTailcat)
	res, ok = reg.ResolveDeepLink(wrapped)
	if !ok || res.Kind != DeepLinkApp || res.EmitURL != wantEmit {
		t.Fatalf("wrapped url: ok=%v res=%+v wantEmit=%q", ok, res, wantEmit)
	}

	// SDK app without custom scheme gets canonical tshell://app/<id>/<subpath> via EmitURL.
	res, ok = reg.ResolveDeepLink("tshell://app/" + notes.ID + "/doc/123?mode=edit#top")
	wantNotes := "tshell://app/notes/doc/123?mode=edit#top"
	if !ok || res.Kind != DeepLinkApp || res.TargetApp.ID != notes.ID || res.EmitURL != wantNotes || res.NavigateRel != "" {
		t.Fatalf("notes route: ok=%v res=%+v want=%q", ok, res, wantNotes)
	}

	// Zero-SDK web app navigates to safe relative URL and rejects protocol-relative //evil.com.
	res, ok = reg.ResolveDeepLink("tshell://app/" + grafana.ID + "/d/cpu?orgId=1#panel-2")
	if !ok || res.Kind != DeepLinkApp || res.TargetApp.ID != grafana.ID || res.EmitURL != "" || res.NavigateRel != "/d/cpu?orgId=1#panel-2" {
		t.Fatalf("grafana route: ok=%v res=%+v", ok, res)
	}
	res, ok = reg.ResolveDeepLink("tshell://app/" + grafana.ID + "//evil.com")
	if !ok || res.Kind != DeepLinkApp || res.NavigateRel != "" || res.EmitURL != "" {
		t.Fatalf("expected //evil.com sanitized, got ok=%v res=%+v", ok, res)
	}

	// Missing app / unknown shorthand yield not_found without exposing secret query params in Action.
	res, ok = reg.ResolveDeepLink("tshell://app/missing/tailcat?" + rawQuery)
	if !ok || res.Kind != DeepLinkNotFound || strings.Contains(res.Action, "SECRET1") || strings.Contains(res.Error, "SECRET1") {
		t.Fatalf("missing app route: ok=%v res=%+v", ok, res)
	}
	res, ok = reg.ResolveDeepLink("tshell://unknown-action?token=SECRET1")
	if !ok || res.Kind != DeepLinkNotFound || strings.Contains(res.Action, "SECRET1") || strings.Contains(res.Error, "SECRET1") {
		t.Fatalf("unknown shorthand route: ok=%v res=%+v", ok, res)
	}

	// Adding a second T3Lite mini-app triggers disambiguation for unqualified tshell://tailcat.
	work, err := reg.Upsert(AppManifest{
		ID:          "t3lite-work",
		Name:        "T3Lite Work",
		EntryType:   EntryTypeURL,
		URL:         "https://work.t3lite.example.com",
		Permissions: []Permission{PermTailcat, PermSecrets, PermShellOpenExternal, PermShellOpenURL, PermShellWindow},
	})
	if err != nil {
		t.Fatal(err)
	}

	res, ok = reg.ResolveDeepLink(shorthandTailcat)
	if !ok || res.Kind != DeepLinkAmbiguous || len(res.Candidates) != 2 {
		t.Fatalf("expected ambiguous with 2 candidates, got ok=%v res=%+v", ok, res)
	}
	if strings.Contains(res.Action, "SECRET1") || res.Action != "tailcat" {
		t.Fatalf("unexpected ambiguous action: %q", res.Action)
	}

	// Explicit addressing still bypasses disambiguation and delivers canonical URL to schemeless clone.
	res, ok = reg.ResolveDeepLink("tshell://app/" + work.ID + "/tailcat?" + rawQuery)
	wantWorkEmit := "tshell://app/t3lite-work/tailcat?" + rawQuery
	if !ok || res.Kind != DeepLinkApp || res.TargetApp.ID != work.ID || res.EmitURL != wantWorkEmit {
		t.Fatalf("explicit work route: ok=%v res=%+v want=%q", ok, res, wantWorkEmit)
	}

	// ResolveDeepLinkForApp resolves the ambiguous shorthand for the chosen candidate.
	res, err = reg.ResolveDeepLinkForApp(shorthandTailcat, work.ID)
	if err != nil || res.Kind != DeepLinkApp || res.TargetApp.ID != work.ID || res.EmitURL != wantWorkEmit {
		t.Fatalf("ResolveDeepLinkForApp(work): err=%v res=%+v want=%q", err, res, wantWorkEmit)
	}
}

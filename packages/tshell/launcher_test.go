package tshell

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenAppSecretStoreMigratesLegacyNonDestructively(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "tailcat-store.json")
	if err := os.WriteFile(legacyPath, []byte(`{"identity":"privkey:legacy"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := OpenAppSecretStore(dir, "t3lite", legacyPath)
	if err != nil {
		t.Fatalf("OpenAppSecretStore: %v", err)
	}
	val, ok := store.Get("identity")
	if !ok || val != "privkey:legacy" {
		t.Fatalf("expected migrated value, got %q ok=%v", val, ok)
	}
	info, err := os.Stat(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600, got %o", perm)
	}
	if _, err := os.Stat(legacyPath); err != nil {
		t.Fatalf("expected legacy store preserved: %v", err)
	}
}

func TestLauncherAPISecurityCRUDAndManifestImport(t *testing.T) {
	dir := t.TempDir()
	reg, err := OpenRegistry(dir, []AppManifest{testT3Builtin()}, "")
	if err != nil {
		t.Fatal(err)
	}
	launcher := NewLauncherServer(reg, LauncherHooks{
		ShellName: "TShell Test",
	})
	if err := launcher.Start(0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = launcher.Shutdown(ctx)
	})

	// HTML page renders.
	pageResp, err := http.Get(launcher.Origin() + "/")
	if err != nil {
		t.Fatal(err)
	}
	pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusOK || pageResp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected launcher page response: status=%d cc=%q", pageResp.StatusCode, pageResp.Header.Get("Cache-Control"))
	}

	// CSRF guards: missing Origin or cross-site Sec-Fetch-Site rejected on POST.
	noOriginReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/apps", strings.NewReader(`{}`))
	noOriginResp, err := http.DefaultClient.Do(noOriginReq)
	if err != nil {
		t.Fatal(err)
	}
	noOriginResp.Body.Close()
	if noOriginResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without Origin, got %d", noOriginResp.StatusCode)
	}

	crossSiteReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/apps", strings.NewReader(`{}`))
	crossSiteReq.Header.Set("Origin", launcher.Origin())
	crossSiteReq.Header.Set("Sec-Fetch-Site", "cross-site")
	crossSiteResp, err := http.DefaultClient.Do(crossSiteReq)
	if err != nil {
		t.Fatal(err)
	}
	crossSiteResp.Body.Close()
	if crossSiteResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site, got %d", crossSiteResp.StatusCode)
	}

	// Create mini-app.
	createReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/apps", strings.NewReader(`{
		"id":"notes",
		"name":"Notes",
		"entryType":"url",
		"url":"https://notes.example.com",
		"permissions":["shell.openExternal","shell.window"]
	}`))
	createReq.Header.Set("Origin", launcher.Origin())
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 creating app, got %d", createResp.StatusCode)
	}

	// State lists t3lite + notes.
	stateResp, err := http.Get(launcher.Origin() + "/__launcher/api/state")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Apps []LauncherAppState `json:"apps"`
	}
	if err := json.NewDecoder(stateResp.Body).Decode(&state); err != nil {
		stateResp.Body.Close()
		t.Fatal(err)
	}
	stateResp.Body.Close()
	if len(state.Apps) != 2 {
		t.Fatalf("expected 2 apps in state, got %d", len(state.Apps))
	}

	// Deleting pinned t3lite returns 403.
	delPinnedReq, _ := http.NewRequest(http.MethodDelete, launcher.Origin()+"/__launcher/api/apps/t3lite", nil)
	delPinnedReq.Header.Set("Origin", launcher.Origin())
	delPinnedResp, err := http.DefaultClient.Do(delPinnedReq)
	if err != nil {
		t.Fatal(err)
	}
	delPinnedResp.Body.Close()
	if delPinnedResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 deleting pinned app, got %d", delPinnedResp.StatusCode)
	}

	// Import manifest fetches draft, strips privileged flags, and does NOT auto-save.
	oversized := strings.Repeat("a", maxManifestFetchBytes+10)
	manifestServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app.json":
			_, _ = w.Write([]byte(`{"id":"board","name":"Board","entryType":"url","url":"https://board.example.com","builtin":true,"pinned":true,"port":49371,"permissions":["secrets"]}`))
		case "/huge.json":
			_, _ = w.Write([]byte(oversized))
		}
	}))
	defer manifestServer.Close()

	impReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/import-manifest", strings.NewReader(`{"url":"`+manifestServer.URL+`/app.json"}`))
	impReq.Header.Set("Origin", launcher.Origin())
	impResp, err := http.DefaultClient.Do(impReq)
	if err != nil {
		t.Fatal(err)
	}
	var impData struct {
		Draft AppManifest `json:"draft"`
	}
	if err := json.NewDecoder(impResp.Body).Decode(&impData); err != nil {
		impResp.Body.Close()
		t.Fatal(err)
	}
	impResp.Body.Close()
	if impResp.StatusCode != http.StatusOK || impData.Draft.ID != "board" || impData.Draft.Pinned || impData.Draft.Port != 0 {
		t.Fatalf("unexpected import draft: status=%d draft=%+v", impResp.StatusCode, impData.Draft)
	}
	if _, exists := reg.Get("board"); exists {
		t.Fatal("import-manifest must NOT auto-persist before user confirmation")
	}

	hugeReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/import-manifest", strings.NewReader(`{"url":"`+manifestServer.URL+`/huge.json"}`))
	hugeReq.Header.Set("Origin", launcher.Origin())
	hugeResp, err := http.DefaultClient.Do(hugeReq)
	if err != nil {
		t.Fatal(err)
	}
	hugeResp.Body.Close()
	if hugeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for >64KB manifest, got %d", hugeResp.StatusCode)
	}

	// Non-http(s) manifest URL rejected.
	badSchemeReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/import-manifest", strings.NewReader(`{"url":"file:///etc/passwd"}`))
	badSchemeReq.Header.Set("Origin", launcher.Origin())
	badSchemeResp, err := http.DefaultClient.Do(badSchemeReq)
	if err != nil {
		t.Fatal(err)
	}
	badSchemeResp.Body.Close()
	if badSchemeResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for file:// manifest URL, got %d", badSchemeResp.StatusCode)
	}

	// Delete non-pinned app.
	delReq, _ := http.NewRequest(http.MethodDelete, launcher.Origin()+"/__launcher/api/apps/notes", nil)
	delReq.Header.Set("Origin", launcher.Origin())
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 deleting notes, got %d", delResp.StatusCode)
	}
}

func TestLauncherPendingLinkAPIHidesSecretsAndEnforcesOrigin(t *testing.T) {
	dir := t.TempDir()
	reg, err := OpenRegistry(dir, []AppManifest{testT3Builtin()}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Upsert(AppManifest{
		ID:          "t3lite-work",
		Name:        "T3Lite Work",
		EntryType:   EntryTypeURL,
		URL:         "https://work.example.com",
		Permissions: []Permission{PermTailcat, PermShellOpenURL},
	}); err != nil {
		t.Fatal(err)
	}

	rt := &Runtime{
		registry: reg,
	}
	secretURL := "tshell://tailcat?v=1&address=tcSuperSecretAddr&port=3773&environmentId=env-1&pairingCode=ONCE999"
	res, ok := reg.ResolveDeepLink(secretURL)
	if !ok || res.Kind != DeepLinkAmbiguous {
		t.Fatalf("expected ambiguous resolution, got ok=%v res=%+v", ok, res)
	}
	rt.setPendingLink(res)

	var chosenID, chosenApp, dismissedID string
	launcher := NewLauncherServer(reg, LauncherHooks{
		ShellName:      "TShell Test",
		GetPendingLink: rt.getPendingLinkView,
		OnChoosePendingLink: func(promptID, appID string) error {
			chosenID, chosenApp = promptID, appID
			rt.mu.Lock()
			rt.pendingLink = nil
			rt.mu.Unlock()
			return nil
		},
		OnDismissPendingLink: func(promptID string) {
			dismissedID = promptID
			rt.DismissPendingLink(promptID)
		},
	})
	if err := launcher.Start(0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = launcher.Shutdown(ctx)
	})

	// State exposes candidates without leaking raw URL, address, or pairingCode.
	stateResp, err := http.Get(launcher.Origin() + "/__launcher/api/state")
	if err != nil {
		t.Fatal(err)
	}
	var bodyBuf strings.Builder
	buf := make([]byte, 4096)
	for {
		n, readErr := stateResp.Body.Read(buf)
		if n > 0 {
			bodyBuf.Write(buf[:n])
		}
		if readErr != nil {
			break
		}
	}
	stateResp.Body.Close()
	rawState := bodyBuf.String()
	for _, secret := range []string{"tcSuperSecretAddr", "ONCE999", "pairingCode"} {
		if strings.Contains(rawState, secret) {
			t.Fatalf("state leaked secret %q: %s", secret, rawState)
		}
	}
	var state struct {
		PendingLink *LauncherPendingLinkView `json:"pendingLink"`
	}
	if err := json.Unmarshal([]byte(rawState), &state); err != nil || state.PendingLink == nil {
		t.Fatalf("expected pendingLink in state, err=%v raw=%s", err, rawState)
	}
	if state.PendingLink.Kind != DeepLinkAmbiguous || len(state.PendingLink.Candidates) != 2 {
		t.Fatalf("unexpected pendingLink: %+v", state.PendingLink)
	}

	// Rejects missing Origin on choose.
	badReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/pending-link/choose", strings.NewReader(`{"id":"`+state.PendingLink.ID+`","appId":"t3lite-work"}`))
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without Origin, got %d", badResp.StatusCode)
	}

	// Valid choose clears pendingLink.
	chooseReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/pending-link/choose", strings.NewReader(`{"id":"`+state.PendingLink.ID+`","appId":"t3lite-work"}`))
	chooseReq.Header.Set("Origin", launcher.Origin())
	chooseResp, err := http.DefaultClient.Do(chooseReq)
	if err != nil {
		t.Fatal(err)
	}
	chooseResp.Body.Close()
	if chooseResp.StatusCode != http.StatusOK || chosenID != state.PendingLink.ID || chosenApp != "t3lite-work" {
		t.Fatalf("unexpected choose result: status=%d id=%q app=%q", chooseResp.StatusCode, chosenID, chosenApp)
	}

	// Dismiss endpoint clears a newly set pending link.
	rt.setPendingLink(res)
	nextID := rt.getPendingLinkView().ID
	dismissReq, _ := http.NewRequest(http.MethodPost, launcher.Origin()+"/__launcher/api/pending-link/dismiss", strings.NewReader(`{"id":"`+nextID+`"}`))
	dismissReq.Header.Set("Origin", launcher.Origin())
	dismissResp, err := http.DefaultClient.Do(dismissReq)
	if err != nil {
		t.Fatal(err)
	}
	dismissResp.Body.Close()
	if dismissResp.StatusCode != http.StatusOK || dismissedID != nextID || rt.getPendingLinkView() != nil {
		t.Fatalf("unexpected dismiss result: status=%d dismissedID=%q view=%+v", dismissResp.StatusCode, dismissedID, rt.getPendingLinkView())
	}
}

package skills

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalInstallCopyIndependenceAndRefresh(t *testing.T) {
	baseDir := t.TempDir()
	svc, err := New(baseDir)
	if err != nil {
		t.Fatal(err)
	}

	srcDir := filepath.Join(t.TempDir(), "my-helper")
	if err := os.MkdirAll(filepath.Join(srcDir, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	v1 := "---\nname: My Helper\ndescription: Version one\n---\n# My Helper\n\nFollow v1.\n"
	if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "notes", "extra.txt"), []byte("extra-v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	sum, _, err := svc.Install(context.Background(), InstallRequest{
		SourceKind:     "local",
		LocalPath:      srcDir,
		DefaultEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ID != "my-helper" || sum.Name != "My Helper" || sum.Description != "Version one" || !sum.DefaultEnabled {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	if sum.Source.Kind != "local" || sum.Source.LocalPath != srcDir {
		t.Fatalf("unexpected source: %+v", sum.Source)
	}

	// Mutate and remove original source; managed copy must stay intact.
	if err := os.RemoveAll(srcDir); err != nil {
		t.Fatal(err)
	}
	detail, err := svc.Get(sum.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Content != v1 {
		t.Fatalf("managed copy should be independent from source, got %q", detail.Content)
	}

	// Recreate source with v2 and set a thread override; refresh must preserve defaultEnabled and overrides.
	if _, err := svc.SetThread("t1", map[string]bool{sum.ID: false}, false); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	v2 := "---\nname: My Helper\ndescription: Version two\n---\n# My Helper\n\nFollow v2.\n"
	if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte(v2), 0o644); err != nil {
		t.Fatal(err)
	}

	refreshed, _, err := svc.Refresh(context.Background(), sum.ID)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Description != "Version two" || !refreshed.DefaultEnabled {
		t.Fatalf("unexpected refreshed summary: %+v", refreshed)
	}
	detail2, err := svc.Get(sum.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail2.Content != v2 {
		t.Fatalf("expected refreshed content v2, got %q", detail2.Content)
	}
	st, err := svc.GetThread("t1")
	if err != nil {
		t.Fatal(err)
	}
	if val, ok := st.Overrides[sum.ID]; !ok || val != false {
		t.Fatalf("expected thread override preserved after refresh, got %+v", st)
	}
}

func TestLocalSingleFileInstallAndManualLifecycle(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	singleFile := filepath.Join(t.TempDir(), "custom-review.md")
	if err := os.WriteFile(singleFile, []byte("# Custom Review\nCheck tests.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, _, err := svc.Install(context.Background(), InstallRequest{
		SourceKind: "local",
		LocalPath:  singleFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ID != "custom-review" || sum.Name != "Custom Review" {
		t.Fatalf("unexpected single-file summary: %+v", sum)
	}

	manual, _, err := svc.Install(context.Background(), InstallRequest{
		SourceKind:  "manual",
		Name:        "Deploy Notes",
		Description: "Deploy rules",
		Content:     "Always back up first.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if manual.ID != "deploy-notes" || manual.Source.Kind != "manual" {
		t.Fatalf("unexpected manual summary: %+v", manual)
	}
	updated, _, err := svc.UpdateContent(manual.ID, "---\nname: Deploy Notes v2\ndescription: Updated\n---\nNew body.\n")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Deploy Notes v2" || updated.Description != "Updated" {
		t.Fatalf("unexpected updated summary: %+v", updated)
	}
	remaining, err := svc.Remove(manual.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].ID != sum.ID {
		t.Fatalf("unexpected remaining skills: %+v", remaining)
	}
}

func TestGitInstallSubpathAndRefresh(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	skillDir := filepath.Join(repoDir, "skills", "alpha")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: Alpha\ndescription: First commit\n---\nBody 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "initial")

	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sum, _, err := svc.Install(context.Background(), InstallRequest{
		SourceKind: "git",
		URL:        "file://" + repoDir,
		Subpath:    "skills/alpha",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sum.ID != "alpha" || sum.Source.Kind != "git" || sum.Source.Subpath != "skills/alpha" {
		t.Fatalf("unexpected git summary: %+v", sum)
	}

	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: Alpha\ndescription: Second commit\n---\nBody 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "update")

	refreshed, _, err := svc.Refresh(context.Background(), sum.ID)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Description != "Second commit" {
		t.Fatalf("expected refreshed git description, got %+v", refreshed)
	}
}

func TestScanLocalThreadOverridesAndValidation(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scanRoot := t.TempDir()
	skillA := filepath.Join(scanRoot, "skill-a")
	if err := os.MkdirAll(skillA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillA, "SKILL.md"), []byte("---\nname: Skill A\ndescription: Discovered\n---\nUse A.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	candidates := svc.ScanLocal([]string{scanRoot})
	var found *LocalCandidate
	for i := range candidates {
		if candidates[i].LocalPath == skillA {
			found = &candidates[i]
			break
		}
	}
	if found == nil || found.AlreadyInstalled {
		t.Fatalf("expected undiscovered candidate for %s, got %+v", skillA, candidates)
	}

	if _, _, err := svc.Install(context.Background(), InstallRequest{
		SourceKind: "local",
		LocalPath:  skillA,
	}); err != nil {
		t.Fatal(err)
	}
	candidates2 := svc.ScanLocal([]string{scanRoot})
	for _, c := range candidates2 {
		if c.LocalPath == skillA && !c.AlreadyInstalled {
			t.Fatalf("expected candidate marked alreadyInstalled after import")
		}
	}

	if _, _, err := svc.SetDefaultEnabled("skill-a", true); err != nil {
		t.Fatal(err)
	}
	activeDefault := svc.ActiveForThread("thread-default")
	if len(activeDefault) != 1 || activeDefault[0].ID != "skill-a" {
		t.Fatalf("expected skill-a active by default, got %+v", activeDefault)
	}
	if _, err := svc.SetThread("thread-off", map[string]bool{"skill-a": false}, false); err != nil {
		t.Fatal(err)
	}
	if active := svc.ActiveForThread("thread-off"); len(active) != 0 {
		t.Fatalf("expected skill-a disabled on thread-off, got %+v", active)
	}
	if _, err := svc.SetThread("thread-off", nil, true); err != nil {
		t.Fatal(err)
	}
	if active := svc.ActiveForThread("thread-off"); len(active) != 1 {
		t.Fatalf("expected reset to restore default enabled, got %+v", active)
	}

	if _, _, err := svc.Install(context.Background(), InstallRequest{
		SourceKind: "manual",
		ID:         "../escape",
		Content:    "bad",
	}); err == nil || !strings.Contains(err.Error(), "Skill id must start") {
		t.Fatalf("expected invalid id rejection, got %v", err)
	}
}

func TestActiveForTurnInlineMentions(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Install(context.Background(), InstallRequest{
		SourceKind:     "manual",
		ID:             "my-skill",
		Name:           "My Skill",
		Content:        "Use my skill carefully.",
		DefaultEnabled: false,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Install(context.Background(), InstallRequest{
		SourceKind:     "manual",
		ID:             "always-on",
		Name:           "Always On",
		Content:        "Always active.",
		DefaultEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetThread("t-disabled", map[string]bool{"my-skill": false}, false); err != nil {
		t.Fatal(err)
	}

	// Mentioning a disabled skill activates it for this turn without duplicating already-enabled skills.
	active := svc.ActiveForTurn("t-disabled", "Please use $my-skill and $ALWAYS-ON, budget $100 or $50k.")
	ids := make([]string, 0, len(active))
	for _, sk := range active {
		ids = append(ids, sk.ID)
	}
	if len(ids) != 2 || !(ids[0] == "always-on" && ids[1] == "my-skill" || ids[0] == "my-skill" && ids[1] == "always-on") {
		t.Fatalf("expected exactly [always-on, my-skill], got %v", ids)
	}

	// Numeric/currency literals do not trigger skills.
	onlyDefault := svc.ActiveForTurn("t-disabled", "Cost is $100, $1_000, $50k, $2m, $1e5.")
	if len(onlyDefault) != 1 || onlyDefault[0].ID != "always-on" {
		t.Fatalf("expected only always-on for numeric tokens, got %+v", onlyDefault)
	}
}

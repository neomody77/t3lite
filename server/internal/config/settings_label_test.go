package config

import (
	"reflect"
	"testing"
)

func TestRenameThreadLabelUpdatesFoldersAndHiddenInOrder(t *testing.T) {
	dir := t.TempDir()
	svc, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(Object{
		"folderThreadTags": []any{"Alpha", "  SSP  ", "Gamma"},
		"hiddenThreadTags": []any{"SSP", "Other"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	out, err := svc.RenameThreadLabel("SSP", "Core")
	if err != nil {
		t.Fatal(err)
	}
	wantFolders := []any{"Alpha", "Core", "Gamma"}
	if !reflect.DeepEqual(out["folderThreadTags"], wantFolders) {
		t.Fatalf("folderThreadTags = %#v, want %#v", out["folderThreadTags"], wantFolders)
	}
	wantHidden := []any{"Core", "Other"}
	if !reflect.DeepEqual(out["hiddenThreadTags"], wantHidden) {
		t.Fatalf("hiddenThreadTags = %#v, want %#v", out["hiddenThreadTags"], wantHidden)
	}
	if !HasTagInSlice(out["folderThreadTags"], "Core") || HasTagInSlice(out["folderThreadTags"], "SSP") {
		t.Fatalf("HasTagInSlice mismatch on %#v", out["folderThreadTags"])
	}
}

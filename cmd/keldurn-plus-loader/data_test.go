package main

import (
	"os"
	"path/filepath"
	"testing"
)

// vdNativeHome lays out an official vd-native install: <home>/profile/client/Data with the archives.
func vdNativeHome(t *testing.T, keldurn string) string {
	t.Helper()
	data := filepath.Join(keldurn, "vd-native", "profile", "client", "Data")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range dataArchives {
		if err := os.WriteFile(filepath.Join(data, name), []byte("MPQ"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return data
}

func TestDataDirForAcceptsEveryLevelOfTheVdNativeInstall(t *testing.T) {
	keldurn := filepath.Join(t.TempDir(), "Keldurn")
	data := vdNativeHome(t, keldurn)
	home := filepath.Join(keldurn, "vd-native")
	for _, dir := range []string{keldurn, home, filepath.Join(home, "profile"), filepath.Join(home, "profile", "client"), data} {
		got, ok := dataDirFor(dir)
		if !ok || got != data {
			t.Errorf("dataDirFor(%s) = %q, %v; want %q", dir, got, ok, data)
		}
	}
}

func TestDataDirForRejectsThePreTurtleContentStore(t *testing.T) {
	store := filepath.Join(t.TempDir(), "Keldurn", "KeldurnData", "Data")
	if err := os.MkdirAll(filepath.Join(store, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "manifest-0.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(filepath.Dir(store)), store} {
		if got, ok := dataDirFor(dir); ok {
			t.Errorf("dataDirFor(%s) = %q; the content store is not game data any more", dir, got)
		}
	}
}

func TestFindDataDirLooksInLocalAppData(t *testing.T) {
	base := t.TempDir()
	data := vdNativeHome(t, filepath.Join(base, "Keldurn"))
	t.Setenv("LOCALAPPDATA", base)
	if got, ok := findDataDir(t.TempDir()); !ok || got != data {
		t.Fatalf("findDataDir = %q, %v; want %q", got, ok, data)
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if got, ok := findDataDir(t.TempDir()); ok {
		t.Fatalf("findDataDir found %q in an empty LOCALAPPDATA", got)
	}
}

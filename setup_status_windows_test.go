//go:build setupdemo

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSetupAddonStatus(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "Interface", "AddOns", addonName)
	tocPath, scriptPath := filepath.Join(target, addonTOC), filepath.Join(target, "Tracker.lua")
	bundledTOC, _, err := readBundledAddon()
	if err != nil {
		t.Fatal(err)
	}
	_, bundled, err := addonVersion(bundledTOC)
	if err != nil {
		t.Fatal(err)
	}
	check := func(label, action, detail string) {
		t.Helper()
		want := setupTrackerStatus{label, action, detail}
		if got := setupAddonStatus(root); got != want {
			t.Fatalf("addon status = %+v, want %+v", got, want)
		}
	}
	check("Tracker needs installation", "&Install tracker", "Bundled tracker "+bundled)
	if _, err := installAddon(root, false); err != nil {
		t.Fatal(err)
	}
	check("Tracker installed", "", "Tracker "+bundled)
	if err := os.Remove(scriptPath); err != nil {
		t.Fatal(err)
	}
	check("Tracker files need repair", "&Repair tracker", "Tracker "+bundled)
	writeFixture(t, tocPath, versionLine.ReplaceAllString(string(bundledTOC), "## Version: 0.0.1"))
	check("Tracker update available", "&Update tracker", "Tracker 0.0.1 → "+bundled)
	writeFixture(t, tocPath, versionLine.ReplaceAllString(string(bundledTOC), "## Version: 99.0.0"))
	check("Tracker installed", "", "Tracker 99.0.0")
	writeFixture(t, tocPath, "## Version: 99.0.0\n")
	check("Installed tracker is unrecognized", "", "")
}

func TestSetupRemembersWoWFolder(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	root := filepath.Join(t.TempDir(), "WoW in a custom folder", "_forever_")
	writeFixture(t, filepath.Join(root, "Wow.exe"), "")
	if err := rememberSetupWoWRoot(root); err != nil {
		t.Fatal(err)
	}
	if got := setupWoWRoot(); got != root {
		t.Fatalf("saved folder = %q, want %q", got, root)
	}
}

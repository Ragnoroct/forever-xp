package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadNotepadConfigAndResolveForever(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "WoW [test]")
	root := filepath.Join(parent, "_forever_")
	writeFixture(t, filepath.Join(root, "Wow.exe"), "")
	configPath := filepath.Join(parent, "config.txt")
	if cfg, err := loadConfig(configPath); err != nil || cfg != (config{}) {
		t.Fatalf("default config = %+v, %v", cfg, err)
	}
	writeFixture(t, configPath, "\ufeff# Test\r\nwow_path=\""+parent+"\"\r\ncharacter=Élan Leaf\r\n")
	cfg, err := loadConfig(configPath)
	if err != nil || cfg.wowPath != parent || cfg.character != "Élan Leaf" {
		t.Fatalf("read config = %+v, %v", cfg, err)
	}
	if got, err := discoverWoW(cfg.wowPath); err != nil || got != root {
		t.Fatalf("discover = %q, %v; want %q", got, err, root)
	}
	writeFixture(t, filepath.Join(parent, "_retail_", "Wow.exe"), "")
	if _, err := discoverWoW(filepath.Join(parent, "_retail_")); err == nil {
		t.Fatal("accepted a Retail path")
	}
}

func TestInstallBundledAddonAndUpdateOlderManagedCopy(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "Interface", "AddOns", addonName)
	tocPath := filepath.Join(target, addonName+".toc")
	scriptPath := filepath.Join(target, "Tracker.lua")
	if message, err := installAddon(root, true); err != nil || !strings.Contains(message, "Try /reload") {
		t.Fatalf("first install while WoW is running = %q, %v", message, err)
	}
	bundledTOC, err := os.ReadFile(tocPath)
	if err != nil {
		t.Fatal(err)
	}
	bundledScript, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	_, version, err := addonVersion(bundledTOC)
	if err != nil || !bytes.Contains(bundledScript, []byte(`local addonVersion = "`+version+`"`)) {
		t.Fatalf("bundled Lua capture version differs from TOC version %q: %v", version, err)
	}
	olderTOC := versionLine.ReplaceAllString(string(bundledTOC), "## Version: 0.0.1")
	writeFixture(t, tocPath, olderTOC+"\nExtra.lua\n")
	writeFixture(t, scriptPath, "-- old version")
	writeFixture(t, filepath.Join(target, "local.txt"), "extra file")
	if _, err := installAddon(root, true); !errors.Is(err, errUpdateWhileRunning) {
		t.Fatalf("update while WoW is running = %v", err)
	}
	if got, err := os.ReadFile(scriptPath); err != nil || string(got) != "-- old version" {
		t.Fatalf("running version changed before WoW closed: %q, %v", got, err)
	}
	writeFixture(t, tocPath, strings.Replace(olderTOC, "## Notes:", "## Notes: Older version.", 1))
	if message, err := installAddon(root, true); err != nil || !strings.Contains(message, "Use /reload") {
		t.Fatalf("compatible update while WoW is running = %q, %v", message, err)
	}
	for path, want := range map[string][]byte{tocPath: bundledTOC, scriptPath: bundledScript, filepath.Join(target, "local.txt"): []byte("extra file")} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("unexpected file content at %s: %v", path, err)
		}
	}
	writeFixture(t, tocPath, "## Version: 0.0.1\n")
	if _, err := installAddon(root, false); err == nil {
		t.Fatal("accepted an unmanaged addon")
	}
}

func TestParseVersionedSnapshot(t *testing.T) {
	const fields = `|1700000000|25|2345|42000|54657374204c656166`
	for _, tc := range []struct {
		record, ruleset, version, event string
	}{
		{"FXP1" + fields, "", "", ""},
		{"FXP2" + fields + "|PVE", "PVE", "", ""},
		{"FXP3" + fields + "|PVE|0.1.3|PLAYER_LEVEL_UP", "PVE", "0.1.3", "PLAYER_LEVEL_UP"},
		{"FXP3" + fields + "||0.1.3|PLAYER_XP_UPDATE", "", "0.1.3", "PLAYER_XP_UPDATE"},
	} {
		saved, err := parseSnapshot([]byte(`ForeverXPTrackerSnapshot = "` + tc.record + `"`))
		if err != nil || saved.ruleset != tc.ruleset || saved.addonVersion != tc.version ||
			saved.captureEvent != tc.event || saved.savedAt.Unix() != 1700000000 || saved.level != 25 {
			t.Fatalf("parse %q = %+v, %v", tc.record, saved, err)
		}
	}
	for _, suffix := range []string{"|PVE", "|PVE|0.1.3", "|PVE|dev|PLAYER_LEVEL_UP", "|PVE|0.1.3|"} {
		if _, err := parseSnapshot([]byte(`ForeverXPTrackerSnapshot = "FXP3` + fields + suffix + `"`)); err == nil {
			t.Fatalf("accepted incomplete or invalid metadata %q", suffix)
		}
	}
}

func TestScanSavedXPByNameAndTimestamp(t *testing.T) {
	root := filepath.Join(t.TempDir(), "WoW [test]")
	folder := filepath.Join(root, "WTF", "Account", "Account", "Realm")
	path := func(name string) string {
		return filepath.Join(folder, name, "SavedVariables", addonName+".lua")
	}
	writeFixture(t, path("Character"), "\r\nForeverXPTrackerSnapshot = \"FXP1|1700000000|18|320|1000|c3896c616e204c656166\"\r\n")
	writeFixture(t, path("Alt"), "ForeverXPTrackerSnapshot = \"FXP1|1700000060|12|400|1000|416c74204c656166\"")
	writeFixture(t, path("Partial"), "ForeverXPTrackerSnapshot = \"FXP1|1700000120|19|")
	writeFixture(t, path("Code"), "ForeverXPTrackerSnapshot = \"FXP1|1700000180|19|2|1000|4142\"\nerror('do not execute')")
	saved, err := latestSnapshot(root, "")
	if err != nil || saved.pickerLabel() != "Pending | Alt Leaf" {
		t.Fatalf("latest = %v, %v", saved, err)
	}
	saved, err = latestSnapshot(root, "élan leaf")
	if err != nil || saved.level != 18 || saved.xp != 320 || saved.maxXP != 1000 {
		t.Fatalf("character snapshot = %v, %v", saved, err)
	}
}

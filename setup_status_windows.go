//go:build setupdemo

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const setupVersion = "0.1.7"

type setupTrackerStatus struct {
	label, action, detail string
}

func setupAddonStatus(root string) setupTrackerStatus {
	if root == "" {
		return setupTrackerStatus{label: "Choose your WoW folder first."}
	}
	toc, script, err := readBundledAddon()
	if err != nil {
		return setupTrackerStatus{label: "Bundled tracker unavailable"}
	}
	bundled, bundledLabel, err := addonVersion(toc)
	if err != nil {
		return setupTrackerStatus{label: "Bundled tracker version unavailable"}
	}
	target := filepath.Join(root, "Interface", "AddOns", addonName)
	installedTOC, err := os.ReadFile(filepath.Join(target, addonTOC))
	if errors.Is(err, os.ErrNotExist) {
		return setupTrackerStatus{"Tracker needs installation", "&Install tracker", "Bundled tracker " + bundledLabel}
	}
	if err != nil {
		return setupTrackerStatus{label: "Couldn’t read installed tracker"}
	}
	installed, installedLabel, err := managedAddonVersion(installedTOC)
	if err != nil {
		return setupTrackerStatus{label: "Installed tracker is unrecognized"}
	}
	switch slices.Compare(installed, bundled) {
	case -1:
		return setupTrackerStatus{"Tracker update available", "&Update tracker", fmt.Sprintf("Tracker %s → %s", installedLabel, bundledLabel)}
	case 1:
		return setupTrackerStatus{label: "Tracker installed", detail: "Tracker " + installedLabel}
	}
	installedScript, err := os.ReadFile(filepath.Join(target, "Tracker.lua"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return setupTrackerStatus{label: "Couldn’t verify tracker files", detail: "Tracker " + installedLabel}
	}
	if !bytes.Equal(installedTOC, toc) || !bytes.Equal(installedScript, script) {
		return setupTrackerStatus{"Tracker files need repair", "&Repair tracker", "Tracker " + installedLabel}
	}
	return setupTrackerStatus{label: "Tracker installed", detail: "Tracker " + installedLabel}
}

func setupFolderPreference() string {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "ForeverXP", "wow-folder.txt")
	}
	return ""
}

func setupWoWRoot() string {
	if path := setupFolderPreference(); path != "" {
		if contents, err := os.ReadFile(path); err == nil {
			if root := foreverRoot(strings.TrimSpace(string(contents))); root != "" {
				return root
			}
		}
	}
	root, _ := discoverWoW("")
	return root
}

func rememberSetupWoWRoot(root string) error {
	path := setupFolderPreference()
	if path == "" {
		return errors.New("Windows user profile unavailable")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return replaceFile(path, []byte(root))
}

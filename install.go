package main

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
)

const addonName = "ForeverXPTracker"
const addonTOC = addonName + ".toc"

//go:embed addon/ForeverXPTracker/*
var addonFiles embed.FS

var (
	versionLine    = regexp.MustCompile(`(?m)^## Version: ([0-9]+)\.([0-9]+)\.([0-9]+)\r?$`)
	reloadMetadata = regexp.MustCompile(`(?m)^## (Version|Notes):[^\n]*\n?`)
)

var errUpdateWhileRunning = errors.New("Addon update ready. Close WoW Forever to apply it.")

func addonVersion(toc []byte) ([]int, string, error) {
	match := versionLine.FindSubmatch(toc)
	if len(match) != 4 {
		return nil, "", errors.New("expected a three-part version in the addon TOC")
	}
	version := make([]int, 3)
	for i := range version {
		var err error
		version[i], err = strconv.Atoi(string(match[i+1]))
		if err != nil {
			return nil, "", err
		}
	}
	return version, fmt.Sprintf("%d.%d.%d", version[0], version[1], version[2]), nil
}

func readBundledAddon() (toc, script []byte, err error) {
	base := "addon/" + addonName + "/"
	toc, err = addonFiles.ReadFile(base + addonTOC)
	if err != nil {
		return nil, nil, err
	}
	script, err = addonFiles.ReadFile(base + "Tracker.lua")
	return toc, script, err
}

func managedAddonVersion(toc []byte) ([]int, string, error) {
	if !bytes.Contains(bytes.ReplaceAll(toc, []byte("\r\n"), []byte("\n")), []byte("\n## X-ForeverXPTracker: managed\n")) {
		return nil, "", errors.New("missing the Forever XP ownership marker")
	}
	return addonVersion(toc)
}

func addonLoadPlan(toc []byte) []byte {
	// Existing Lua files can reload in place. Preserve every TOC directive that
	// may affect loading, including the interface, file list, and saved variables.
	return reloadMetadata.ReplaceAll(bytes.ReplaceAll(toc, []byte("\r\n"), []byte("\n")), nil)
}

func installForCurrentSession(root string) (string, error) {
	running, err := wowIsRunning(root)
	if err != nil {
		return "", err
	}
	return installAddon(root, running)
}

func installAddon(root string, wowRunning bool) (string, error) {
	toc, script, err := readBundledAddon()
	if err != nil {
		return "", err
	}
	bundled, label, err := addonVersion(toc)
	if err != nil {
		return "", err
	}

	addons := filepath.Join(root, "Interface", "AddOns")
	target := filepath.Join(addons, addonName)
	info, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(addons, 0o755); err != nil {
			return "", err
		}
		stage, err := os.MkdirTemp(addons, ".forever-xp-")
		if err != nil {
			return "", err
		}
		defer os.Remove(stage)
		defer os.Remove(filepath.Join(stage, addonTOC))
		defer os.Remove(filepath.Join(stage, "Tracker.lua"))
		if err := os.WriteFile(filepath.Join(stage, "Tracker.lua"), script, 0o644); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(stage, addonTOC), toc, 0o644); err != nil {
			return "", err
		}
		if err := os.Rename(stage, target); err != nil {
			return "", err
		}
		message := "Installed addon " + label + "."
		if wowRunning {
			message += " Try /reload. If Forever XP Tracker is missing from AddOns, restart WoW once."
		}
		return message, nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s already exists and is not an addon directory", target)
	}

	tocPath := filepath.Join(target, addonTOC)
	installedTOC, err := os.ReadFile(tocPath)
	if err != nil {
		return "", fmt.Errorf("cannot identify existing addon at %s: %w", target, err)
	}
	installed, installedLabel, err := managedAddonVersion(installedTOC)
	if err != nil {
		return "", fmt.Errorf("cannot identify existing addon at %s: %w", target, err)
	}
	if slices.Compare(installed, bundled) > 0 {
		return "Kept newer addon " + installedLabel + ".", nil
	}

	scriptPath := filepath.Join(target, "Tracker.lua")
	oldScript, err := os.ReadFile(scriptPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if bytes.Equal(oldScript, script) && bytes.Equal(installedTOC, toc) {
		return "Addon " + label + " is current.", nil
	}
	if wowRunning && (errors.Is(err, fs.ErrNotExist) || !bytes.Equal(addonLoadPlan(installedTOC), addonLoadPlan(toc))) {
		return "", errUpdateWhileRunning
	}
	// Publish the script before the version marker so an interrupted update can be retried.
	if err := replaceFile(scriptPath, script); err != nil {
		return "", err
	}
	if err := replaceFile(tocPath, toc); err != nil {
		return "", err
	}
	message := "Updated addon to " + label + "."
	if wowRunning {
		message += " Use /reload to load the update."
	}
	return message, nil
}

func replaceFile(path string, content []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".forever-xp-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(content)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

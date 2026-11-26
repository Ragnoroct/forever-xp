package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func discoverWoW(override string) (string, error) {
	if override != "" {
		if root := foreverRoot(override); root != "" {
			return root, nil
		}
		return "", fmt.Errorf("wow_path must name an absolute WoW Forever folder or its parent: %s", override)
	}

	rows, err := runningWoW()
	if err != nil {
		return "", err
	}
	var candidates []string
	for _, row := range rows {
		if root := foreverRoot(filepath.Dir(row)); root != "" && strings.EqualFold(root, filepath.Dir(row)) {
			candidates = append(candidates, root)
		}
	}
	if len(candidates) == 0 {
		candidates = registeredInstallPaths()
		for drive := 'A'; drive <= 'Z'; drive++ {
			base := string(drive) + `:\`
			for _, parent := range []string{"", "Games", "Program Files (x86)", "Program Files"} {
				candidates = append(candidates, filepath.Join(base, parent, "World of Warcraft"))
			}
		}
	}

	var matches []string
	seen := make(map[string]bool)
	for _, candidate := range candidates {
		root := foreverRoot(candidate)
		if root != "" && !seen[strings.ToLower(root)] {
			matches = append(matches, root)
			seen[strings.ToLower(root)] = true
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("WoW Forever was not found. Set wow_path in config.txt or run discover while WoW Forever is open")
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("multiple WoW Forever installs found. Set wow_path to one of: %s", strings.Join(matches, ", "))
	}
}

func foreverRoot(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	path = filepath.Clean(path)
	if !strings.EqualFold(filepath.Base(path), "_forever_") {
		path = filepath.Join(path, "_forever_")
	}
	for _, name := range []string{"Wow.exe", "Wow-64.exe"} {
		if info, err := os.Stat(filepath.Join(path, name)); err == nil && info.Mode().IsRegular() {
			return path
		}
	}
	return ""
}

func wowIsRunning(root string) (bool, error) {
	rows, err := runningWoW()
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row == "" || strings.EqualFold(filepath.Dir(row), root) {
			return true, nil
		}
	}
	return false, nil
}

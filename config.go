package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const configTemplate = `# Forever XP Tracker. Open in Notepad. Restart the client after editing.
# Leave wow_path blank to discover WoW Forever. A Battle.net parent folder also works.
# Example: wow_path=D:\Games\WoW\_forever_
wow_path=

# Leave blank for the latest save. Use the full character name to choose one.
character=
`

type config struct {
	wowPath   string
	character string
}

func defaultConfigPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), "config.txt"), nil
}

func loadConfig(path string) (config, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		err = createConfig(path)
		if err != nil {
			return config{}, err
		}
		f, err = os.Open(path)
	}
	if err != nil {
		return config{}, err
	}
	defer f.Close()

	var cfg config
	scanner := bufio.NewScanner(f)
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return config{}, fmt.Errorf("line %d: expected key=value", lineNumber)
		}
		switch strings.TrimSpace(key) {
		case "wow_path":
			cfg.wowPath = strings.Trim(strings.TrimSpace(value), `"`)
		case "character":
			cfg.character = strings.TrimSpace(value)
		default:
			return config{}, fmt.Errorf("line %d: unknown setting %q", lineNumber, key)
		}
	}
	return cfg, scanner.Err()
}

func createConfig(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(configTemplate)
	return errors.Join(writeErr, f.Close())
}

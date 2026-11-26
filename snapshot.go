package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var savedRecord = regexp.MustCompile(`^ForeverXPTrackerSnapshot\s*=\s*"FXP([123])\|([0-9]+)\|([0-9]+)\|([0-9]+)\|([0-9]+)\|([0-9a-f]+)([^"\r\n]*)"$`)
var savedRuleset = regexp.MustCompile(`^\|(PVE|PVP|RP|RP-PVP|HARDCORE)$`)
var savedMetadata = regexp.MustCompile(`^\|(PVE|PVP|RP|RP-PVP|HARDCORE)?\|([0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9})\|(PLAYER_[A-Z_]{1,32})$`)

type snapshot struct {
	character    string
	ruleset      string
	addonVersion string
	captureEvent string
	level        int
	xp           int
	maxXP        int
	savedAt      time.Time
}

func parseSnapshot(contents []byte) (snapshot, error) {
	match := savedRecord.FindStringSubmatch(strings.TrimSpace(strings.TrimPrefix(string(contents), "\ufeff")))
	invalidRecord := errors.New("expected one complete Forever XP snapshot")
	if match == nil {
		return snapshot{}, invalidRecord
	}
	var saved snapshot
	switch match[1] {
	case "1":
		if match[7] != "" {
			return snapshot{}, invalidRecord
		}
	case "2":
		ruleset := savedRuleset.FindStringSubmatch(match[7])
		if ruleset == nil {
			return snapshot{}, invalidRecord
		}
		saved.ruleset = ruleset[1]
	case "3":
		metadata := savedMetadata.FindStringSubmatch(match[7])
		if metadata == nil {
			return snapshot{}, invalidRecord
		}
		saved.ruleset, saved.addonVersion, saved.captureEvent = metadata[1], metadata[2], metadata[3]
	}
	savedAt, timestampErr := strconv.ParseInt(match[2], 10, 64)
	level, levelErr := strconv.Atoi(match[3])
	xp, xpErr := strconv.Atoi(match[4])
	maxXP, maxXPErr := strconv.Atoi(match[5])
	if errors.Join(timestampErr, levelErr, xpErr, maxXPErr) != nil ||
		savedAt <= 0 || level <= 0 || (maxXP > 0 && xp > maxXP) {
		return snapshot{}, errors.New("invalid timestamp or XP values")
	}
	name, err := hex.DecodeString(match[6])
	if err != nil || !utf8.Valid(name) || strings.IndexFunc(string(name), unicode.IsControl) >= 0 {
		return snapshot{}, errors.New("invalid character name")
	}
	saved.character = string(name)
	saved.level, saved.xp, saved.maxXP = level, xp, maxXP
	saved.savedAt = time.Unix(savedAt, 0).UTC()
	return saved, nil
}

func (s snapshot) pickerLabel() string {
	if s.ruleset == "" {
		return "Pending | " + s.character
	}
	return s.ruleset + " | " + s.character
}

func readSnapshot(path string) (snapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return snapshot{}, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return snapshot{}, err
	}
	const limit = 4096
	content, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return snapshot{}, err
	}
	if len(content) > limit {
		return snapshot{}, errors.New("saved snapshot exceeds 4 KiB")
	}
	after, err := os.Stat(path)
	if err != nil {
		return snapshot{}, err
	}
	if !os.SameFile(before, after) || before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) || int64(len(content)) != after.Size() {
		return snapshot{}, errors.New("saved snapshot changed during the read")
	}
	return parseSnapshot(content)
}

func latestSnapshot(root, character string) (snapshot, error) {
	account, files, err := snapshotFiles(root)
	if err != nil {
		return snapshot{}, err
	}
	var latest snapshot
	var unreadable int
	for _, file := range files {
		current, err := readSnapshot(filepath.Join(account, filepath.FromSlash(file)))
		if err != nil {
			unreadable++
			continue
		}
		if character != "" && !strings.EqualFold(current.character, character) {
			continue
		}
		if current.savedAt.After(latest.savedAt) {
			latest = current
		}
	}
	if !latest.savedAt.IsZero() {
		return latest, nil
	}
	if unreadable > 0 {
		return snapshot{}, fmt.Errorf("no matching snapshot (%d unreadable save files). Log in with the addon enabled, then /reload or exit WoW", unreadable)
	}
	if character != "" {
		return snapshot{}, fmt.Errorf("no saved snapshot for %q. Verify character in config.txt, then log in and /reload or exit WoW", character)
	}
	return snapshot{}, errors.New("no saved XP yet. Log in with the addon enabled, then /reload or exit WoW")
}

func snapshotFiles(root string) (string, []string, error) {
	account := filepath.Join(root, "WTF", "Account")
	files, err := fs.Glob(os.DirFS(account), "*/*/*/SavedVariables/"+addonName+".lua")
	return account, files, err
}

func (s snapshot) String() string {
	progress := fmt.Sprintf("%d XP", s.xp)
	if s.maxXP > 0 {
		progress = fmt.Sprintf("%d / %d XP (%.1f%%)", s.xp, s.maxXP, 100*float64(s.xp)/float64(s.maxXP))
	}
	return fmt.Sprintf("%s | level %d | %s | saved %s", s.character, s.level, progress, s.savedAt.Format(time.RFC3339))
}

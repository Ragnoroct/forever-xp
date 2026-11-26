//go:build setupdemo

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Setting this at build time enables actual pairing in the native setup.
var setupServer string

type pilotClient struct {
	base string
	http *http.Client
}

type pilotIdentity struct {
	Token string `json:"device_token"`
	Name  string `json:"discord_username"`
}

type pilotCharacter struct {
	Key  string `json:"game_key"`
	Name string `json:"display_name"`
}

type pilotChannel struct {
	ID      string `json:"channel_id"`
	Name    string `json:"name"`
	Primary string `json:"primary_character_id"`
}

type pilotChoice struct {
	ID, Name string
}

type pilotSyncState struct {
	catalog []pilotCharacter
	sent    map[string]snapshot
	choices []pilotChoice
}

type snapshotUpload struct {
	SavedAt       int64  `json:"saved_at"`
	Level         int    `json:"level"`
	XP            int    `json:"xp"`
	MaxXP         int    `json:"max_xp"`
	AddonVersion  string `json:"addon_version,omitempty"`
	CaptureEvent  string `json:"capture_event,omitempty"`
	ClientVersion string `json:"client_version"`
}

var errPilotUnauthorized = errors.New("Forever XP rejected the code or device credential")

func newPilotClient(base string) (pilotClient, error) {
	endpoint, err := url.Parse(base)
	if err != nil || endpoint.User != nil || endpoint.Hostname() == "" ||
		(endpoint.Path != "" && endpoint.Path != "/") || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return pilotClient{}, errors.New("invalid Forever XP server address")
	}
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && net.ParseIP(endpoint.Hostname()).IsLoopback()) {
		return pilotClient{}, errors.New("Forever XP requires HTTPS for a remote server")
	}
	return pilotClient{
		base: strings.TrimRight(endpoint.String(), "/"),
		http: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func (p pilotClient) request(ctx context.Context, method, path, token string, payload, result any) error {
	var body io.Reader
	if payload != nil {
		content, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(content)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+"/api/v1"+path, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := p.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return errPilotUnauthorized
	}
	if res.StatusCode == http.StatusNotFound && res.Header.Get("Cache-Control") == "no-store" {
		body, err := io.ReadAll(io.LimitReader(res.Body, 1))
		if err == nil && len(body) == 0 {
			return errPilotUnauthorized
		}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Forever XP server returned HTTP %d", res.StatusCode)
	}
	if result == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(result)
}

func (p pilotClient) pair(ctx context.Context, code string) (pilotIdentity, error) {
	var identity pilotIdentity
	err := p.request(ctx, http.MethodPost, "/pair", "", map[string]string{"code": code}, &identity)
	if err == nil && (len(identity.Token) != 43 || identity.Name == "") {
		err = errors.New("Forever XP returned an incomplete account")
	}
	return identity, err
}

func (p pilotClient) channels(ctx context.Context, token string) ([]pilotChannel, error) {
	result := []pilotChannel{}
	err := p.request(ctx, http.MethodGet, "/channels", token, nil, &result)
	return result, err
}

func (p pilotClient) saveSelection(ctx context.Context, token, channel, character string) error {
	ids := []string{}
	if character != "" {
		ids = append(ids, character)
	}
	body := struct {
		IDs     []string `json:"character_ids"`
		Primary string   `json:"primary_character_id"`
	}{ids, character}
	return p.request(ctx, http.MethodPut, "/channels/"+url.PathEscape(channel)+"/selection", token, body, nil)
}

func (p pilotClient) sync(ctx context.Context, root, token string, state *pilotSyncState) (string, error) {
	account, files, err := snapshotFiles(root)
	if err != nil {
		return "", err
	}
	catalog := make([]pilotCharacter, 0, len(files))
	saves := make(map[string]snapshot, len(files))
	for _, file := range files {
		saved, err := readSnapshot(filepath.Join(account, filepath.FromSlash(file)))
		if err != nil {
			continue
		}
		// The pilot keys the catalog by local profile. The account path stays on this PC.
		digest := sha256.Sum256([]byte(strings.ToLower(file)))
		key := hex.EncodeToString(digest[:])
		catalog = append(catalog, pilotCharacter{Key: key, Name: saved.character})
		saves[key] = saved
	}
	if len(catalog) == 0 {
		state.choices = []pilotChoice{}
		return "Log in to WoW and type /reload to save your character.", nil
	}
	if !slices.Equal(state.catalog, catalog) {
		for start := 0; start < len(catalog); start += 100 {
			batch := catalog[start:min(start+100, len(catalog))]
			if err := p.request(ctx, http.MethodPut, "/characters", token, batch, nil); err != nil {
				return "", err
			}
		}
		state.catalog = catalog
	}

	var selections []struct {
		ID       string `json:"character_id"`
		Key      string `json:"game_key"`
		Tracking bool   `json:"tracking"`
	}
	if err := p.request(ctx, http.MethodGet, "/characters", token, nil, &selections); err != nil {
		return "", err
	}
	choices := make([]pilotChoice, 0, len(selections))
	for _, selected := range selections {
		if saved, ok := saves[selected.Key]; ok {
			choices = append(choices, pilotChoice{ID: selected.ID, Name: saved.pickerLabel()})
		}
	}
	state.choices = choices
	var latest snapshot
	for _, selection := range selections {
		saved, exists := saves[selection.Key]
		if !selection.Tracking || !exists {
			delete(state.sent, selection.Key)
			continue
		}
		if state.sent[selection.Key] != saved {
			body := snapshotUpload{
				SavedAt: saved.savedAt.Unix(), Level: saved.level, XP: saved.xp, MaxXP: saved.maxXP,
				AddonVersion: saved.addonVersion, CaptureEvent: saved.captureEvent, ClientVersion: setupVersion,
			}
			path := "/characters/" + url.PathEscape(selection.ID) + "/snapshot"
			if err := p.request(ctx, http.MethodPut, path, token, body, nil); err != nil {
				return "", err
			}
			state.sent[selection.Key] = saved
		}
		if saved.savedAt.After(latest.savedAt) {
			latest = saved
		}
	}
	if latest.savedAt.IsZero() {
		return "Choose a channel and character, then click Save", nil
	}
	return fmt.Sprintf("Synced level %d · WoW saved %s", latest.level, latest.savedAt.Local().Format("3:04 PM")), nil
}

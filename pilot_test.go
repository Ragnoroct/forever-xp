//go:build setupdemo

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type pilotTransport func(*http.Request) (*http.Response, error)

func (f pilotTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPilotRecognizesCredentialDenials(t *testing.T) {
	pilot, err := newPilotClient("http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		status         int
		cache, body    string
		credentialDeny bool
	}{
		{http.StatusUnauthorized, "", "Link this PC first\n", true},
		{http.StatusNotFound, "no-store", "", true},
		{http.StatusNotFound, "", "", false},
		{http.StatusNotFound, "no-store", "upstream error", false},
		{http.StatusForbidden, "no-store", "", false},
	} {
		pilot.http.Transport = pilotTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: test.status,
				Header:     http.Header{"Cache-Control": {test.cache}},
				Body:       io.NopCloser(strings.NewReader(test.body)),
			}, nil
		})
		_, err := pilot.channels(t.Context(), strings.Repeat("A", 43))
		if errors.Is(err, errPilotUnauthorized) != test.credentialDeny {
			t.Errorf("HTTP %d %q %q: %v", test.status, test.cache, test.body, err)
		}
	}
}

func TestPilotPairsAndSendsOnlySelectedXP(t *testing.T) {
	pilot, err := newPilotClient("http://127.0.0.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newPilotClient("http://tracker.example"); err == nil {
		t.Fatal("accepted unencrypted remote transport")
	}
	root := t.TempDir()
	path := func(name string) string {
		return filepath.Join(root, "WTF", "Account", "Account", "Realm", name, "SavedVariables", addonName+".lua")
	}
	writeFixture(t, path("First"), `ForeverXPTrackerSnapshot = "FXP2|1700000000|18|320|1000|4669727374|PVP"`)
	writeFixture(t, path("Second"), `ForeverXPTrackerSnapshot = "FXP3|1700000001|19|400|1000|5365636f6e64|PVE|0.1.3|PLAYER_XP_UPDATE"`)
	token := strings.Repeat("A", 43)
	var firstKey, secondKey string
	var sent, catalogs int
	selected := false
	pilot.http.Transport = pilotTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/v1/pair" && r.Header.Get("Authorization") != "Bearer "+token {
			t.Fatalf("missing device authentication on %s", r.URL.Path)
		}
		body, status := "", http.StatusOK
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/pair":
			body = fmt.Sprintf(`{"device_token":%q,"discord_username":"tester"}`, token)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/characters":
			var list []pilotCharacter
			if err := json.NewDecoder(r.Body).Decode(&list); err != nil || len(list) != 2 || list[0].Name != "First" || list[1].Name != "Second" {
				t.Fatalf("invalid catalog %v: %v", list, err)
			}
			catalogs++
			firstKey, secondKey = list[0].Key, list[1].Key
			status = http.StatusNoContent
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/characters":
			body = fmt.Sprintf(`[{"character_id":"a","game_key":%q,"tracking":false},{"character_id":"b","game_key":%q,"tracking":%t}]`, firstKey, secondKey, selected)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/channels":
			body = `[{"channel_id":"test","name":"fixture-board"}]`
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/channels/test/selection":
			var selection struct {
				IDs     []string `json:"character_ids"`
				Primary string   `json:"primary_character_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&selection); err != nil ||
				len(selection.IDs) != 1 || selection.IDs[0] != "b" || selection.Primary != "b" {
				t.Fatalf("invalid saved selection: %+v, %v", selection, err)
			}
			selected, status = true, http.StatusNoContent
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/characters/b/snapshot":
			var snapshot snapshotUpload
			want := snapshotUpload{1700000001, 19, 400, 1000, "0.1.3", "PLAYER_XP_UPDATE", setupVersion}
			if err := json.NewDecoder(r.Body).Decode(&snapshot); err != nil || snapshot != want {
				t.Fatalf("invalid snapshot %+v: %v", snapshot, err)
			}
			status = http.StatusNoContent
			sent++
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	ctx := context.Background()
	identity, err := pilot.pair(ctx, strings.Repeat("A", 16))
	if err != nil || identity.Name != "tester" {
		t.Fatalf("pair = %q, %v", identity.Name, err)
	}
	state := pilotSyncState{sent: make(map[string]snapshot)}
	if status, err := pilot.sync(ctx, root, identity.Token, &state); err != nil || !strings.Contains(status, "click Save") || sent != 0 {
		t.Fatalf("preselection sync = %q, %v, %d XP uploads", status, err, sent)
	}
	if len(state.choices) != 2 || state.choices[0] != (pilotChoice{ID: "a", Name: "PVP | First"}) ||
		state.choices[1] != (pilotChoice{ID: "b", Name: "PVE | Second"}) {
		t.Fatalf("ruleset picker choices = %+v", state.choices)
	}
	channels, err := pilot.channels(ctx, identity.Token)
	if err != nil || len(channels) != 1 || channels[0].ID != "test" {
		t.Fatalf("channels = %v, %v", channels, err)
	}
	if err := pilot.saveSelection(ctx, identity.Token, channels[0].ID, "b"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if status, err := pilot.sync(ctx, root, identity.Token, &state); err != nil || !strings.Contains(status, "Synced level 19") {
			t.Fatalf("selected sync = %q, %v", status, err)
		}
	}
	if catalogs != 1 || sent != 1 {
		t.Fatalf("expected one catalog and one XP upload, got %d, %d", catalogs, sent)
	}
}

func TestPilotCredentialSurvivesRestart(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	base := "http://127.0.0.1:8080"
	want := pilotIdentity{Token: strings.Repeat("F", 43), Name: "test account"}
	if err := rememberPilotIdentity(base, want); err != nil {
		t.Fatal(err)
	}
	path, err := pilotCredentialPath(base)
	if err != nil {
		t.Fatal(err)
	}
	protected, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(protected), want.Token) {
		t.Fatal("credential was not protected", err)
	}
	if got, err := readPilotIdentity(base); err != nil || got != want {
		t.Fatalf("credential round trip = %v", err)
	}
	forgetPilotIdentity(base)
	if _, err := readPilotIdentity(base); !os.IsNotExist(err) {
		t.Fatal("forgotten credential remained available")
	}
}

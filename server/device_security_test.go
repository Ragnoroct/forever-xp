package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3/driver"
)

func TestDeviceAPIRoutesMaskMissingAndInvalidCredentials(t *testing.T) {
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.db.Close() })
	api := deviceAPI{store: data}.handler()
	for _, route := range []struct{ method, path string }{
		{"GET", "/api/v1/status"},
		{"HEAD", "/api/v1/status"},
		{"POST", "/api/v1/pair"},
		{"POST", "/api/v1/channel-links"},
		{"GET", "/api/v1/channel-links"},
		{"DELETE", "/api/v1/channel-links/20"},
		{"GET", "/api/v1/characters"},
		{"PUT", "/api/v1/characters"},
		{"PUT", "/api/v1/characters/test/snapshot"},
		{"PUT", "/api/v1/characters/test/channel"},
		{"GET", "/api/v1/channels"},
		{"PUT", "/api/v1/channels/20/selection"},
		{"GET", "/"},
		{"GET", "/unknown"},
		{"GET", "/api/v1/unknown"},
		{"GET", "/api/v1/status/"},
		{"GET", "/api/v1//status"},
		{"GET", "/api/v1/channels/../status"},
		{"GET", "/api/v1/%73tatus"},
		{"OPTIONS", "/api/v1/status"},
		{"OPTIONS", "*"},
		{"GET", "/api/v1/pair"},
		{"POST", "/api/v1/status"},
	} {
		for _, header := range []string{"", "Basic invalid", "Bearer " + strings.Repeat("0", 43)} {
			r := httptest.NewRequest(route.method, route.path, strings.NewReader(`{"negative":`))
			if header != "" {
				r.Header.Set("Authorization", header)
			}
			w := httptest.NewRecorder()
			api.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound || w.Body.Len() != 0 ||
				w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "" ||
				w.Header().Get("Location") != "" || w.Header().Get("Allow") != "" ||
				w.Header().Get("WWW-Authenticate") != "" {
				t.Fatalf("%s %s exposed a route or response body: HTTP %d %v", route.method, route.path, w.Code, w.Header())
			}
		}
	}
}

func TestFirstPairingRejectsInvalidAuthorizationHeaders(t *testing.T) {
	ctx := t.Context()
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.db.Close() })
	if err := data.registerChannels("10", map[string]bool{"20": true}); err != nil {
		t.Fatal(err)
	}
	credential := issueTestDeviceLink(t, data, "1", time.Now())
	code, err := data.issueCode(ctx, "20", "1", "Player", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	handler := deviceAPI{store: data, channelsForUser: func(context.Context, string) ([]trackingChannel, error) {
		return []trackingChannel{{ID: "20"}}, nil
	}}.handler()
	body := `{"code":"` + code + `"}`
	for _, values := range [][]string{{""}, {"Bearer invalid"}, {"Bearer " + credential, "Bearer invalid"}} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/channel-links", strings.NewReader(body))
		r.Header["Authorization"] = values
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound || w.Body.Len() != 0 {
			t.Fatalf("pairing accepted an invalid Authorization header: HTTP %d", w.Code)
		}
	}
	deviceRequest(t, handler, http.MethodPost, "/channel-links", "", body, http.StatusOK)
	deviceRequest(t, handler, http.MethodPost, "/channel-links", "", body, http.StatusNotFound)
}

func TestPairingRateLimitAndBodyBound(t *testing.T) {
	ctx := context.Background()
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer data.db.Close()
	if err := data.registerChannels("10", map[string]bool{"20": true}); err != nil {
		t.Fatal(err)
	}
	code, err := data.issueCode(ctx, "20", "1", "Player", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	api := deviceAPI{store: data, channelsForUser: func(context.Context, string) ([]trackingChannel, error) {
		return []trackingChannel{{ID: "20"}}, nil
	}}
	handler := api.handler()
	deviceRequest(t, handler, "POST", "/pair", "", `{"code":"`+strings.Repeat("a", pairBodyLimit)+`"}`, 404)
	for i := range pairBurst - 1 {
		r := httptest.NewRequest("POST", "/api/v1/pair", strings.NewReader(`{"code":"bad"}`))
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i+1))
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:4444", i+1)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound || w.Body.Len() != 0 {
			t.Fatalf("attempt %d got HTTP %d", i+1, w.Code)
		}
	}
	body := `{"code":"` + code + `"}`
	blocked := deviceRequest(t, handler, "POST", "/channel-links", "", body, 404)
	if blocked.Header().Get("Retry-After") != "" {
		t.Fatal("unauthenticated denial exposed the rate limit")
	}
	var response struct {
		Token string `json:"device_token"`
	}
	allowed := deviceRequest(t, api.handler(), "POST", "/pair", "", body, 200)
	if err := json.Unmarshal(allowed.Body.Bytes(), &response); err != nil || response.Token == "" {
		t.Fatalf("a throttled request consumed the pairing code: %v", err)
	}
	deviceRequest(t, handler, "GET", "/characters", response.Token, "", 200)
}

func TestPairingLimitRefillsOneAtATime(t *testing.T) {
	var limiter pairLimiter
	now := time.Unix(1_000, 0)
	for range pairBurst {
		if !limiter.allow(now) {
			t.Fatal("limiter rejected initial burst")
		}
	}
	if limiter.allow(now) || limiter.allow(now.Add(pairRefillTime-time.Nanosecond)) ||
		!limiter.allow(now.Add(pairRefillTime)) || limiter.allow(now.Add(pairRefillTime)) {
		t.Fatal("limiter did not refill exactly one token")
	}
}

func TestDeviceAPIOwnerIsolationAndLinkLifetime(t *testing.T) {
	ctx := context.Background()
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer data.db.Close()
	if err := data.registerChannels("10", map[string]bool{"20": true}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	first := issueTestDeviceLink(t, data, "1", now)
	second := issueTestDeviceLink(t, data, "2", now)
	api := deviceAPI{
		store: data, refresh: func() {},
		channelsForUser: func(context.Context, string) ([]trackingChannel, error) {
			return []trackingChannel{{ID: "20", Name: "Shared"}}, nil
		},
	}.handler()
	deviceRequest(t, api, "PUT", "/characters", first, `[{"game_key":"same","display_name":"First"}]`, 204)
	deviceRequest(t, api, "PUT", "/characters", second, `[{"game_key":"same","display_name":"Second"}]`, 204)
	var catalogs [2][]character
	for i, token := range []string{first, second} {
		result := deviceRequest(t, api, "GET", "/characters", token, "", 200)
		if err := json.Unmarshal(result.Body.Bytes(), &catalogs[i]); err != nil || len(catalogs[i]) != 1 {
			t.Fatalf("account %d did not get only its own catalog: %s, %v", i+1, result.Body, err)
		}
	}
	firstCharacter, secondCharacter := catalogs[0][0], catalogs[1][0]
	if firstCharacter.ID == secondCharacter.ID || firstCharacter.Name != "First" || secondCharacter.Name != "Second" {
		t.Fatalf("same local key replaced a different account's catalog: %v", catalogs)
	}
	selection := `{"character_ids":["` + firstCharacter.ID + `"],"primary_character_id":"` + firstCharacter.ID + `"}`
	deviceRequest(t, api, "PUT", "/channels/20/selection", first, selection, 204)
	deviceRequest(t, api, "PUT", "/channels/20/selection", second, selection, 403)
	deviceRequest(t, api, "PUT", "/channels/99/selection", first, selection, 403)
	channels := deviceRequest(t, api, "GET", "/channels", second, "", 200)
	if strings.Contains(channels.Body.String(), firstCharacter.ID) {
		t.Fatal("GET channels leaked another account's primary selection")
	}
	snapshotPath := "/characters/" + firstCharacter.ID + "/snapshot"
	snapshot := `{"saved_at":100,"level":18,"xp":400,"max_xp":1000}`
	deviceRequest(t, api, "PUT", snapshotPath, second, snapshot, 403)
	deviceRequest(t, api, "PUT", snapshotPath, first, snapshot, 204)

	if owner, err := data.credentialOwner(ctx, first, now.Add(deviceLinkLifetime-time.Second)); err != nil || owner != "1" {
		t.Fatalf("device link expired early: %q, %v", owner, err)
	}
	if _, err := data.credentialOwner(ctx, first, now.Add(deviceLinkLifetime)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("device link accepted at expiry: %v", err)
	}
	if _, err := data.db.Exec("UPDATE linked_devices SET expires_at = ? WHERE owner_discord_user_id = '1'", now.Unix()); err != nil {
		t.Fatal(err)
	}
	deviceRequest(t, api, "GET", "/status", first, "", 404)
	deviceRequest(t, api, "GET", "/characters", first, "", 404)
	deviceRequest(t, api, "PUT", snapshotPath, first, snapshot, 404)
	unused, err := data.issueCode(ctx, "20", "2", "Player", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := data.revokePCs(ctx, "2"); err != nil {
		t.Fatal(err)
	}
	deviceRequest(t, api, "GET", "/status", second, "", 404)
	deviceRequest(t, api, "GET", "/characters", second, "", 404)
	deviceRequest(t, api, "POST", "/pair", "", `{"code":"`+unused+`"}`, 404)
}

func TestUpgradeGivesExistingDeviceLinkFixedGrace(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pilot.db")
	legacy, err := driver.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("A", 43)
	hash := sha256.Sum256([]byte(token))
	_, schemaErr := legacy.Exec(schema)
	_, insertErr := legacy.Exec("INSERT INTO linked_devices VALUES (?, '1')", hash[:])
	closeErr := legacy.Close()
	if schemaErr != nil || insertErr != nil || closeErr != nil {
		t.Fatalf("create legacy database: %v, %v, %v", schemaErr, insertErr, closeErr)
	}
	before := time.Now().Truncate(time.Second)
	var firstExpiry int64
	for range 2 {
		data, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		var expiry int64
		readErr := data.db.QueryRow("SELECT expires_at FROM linked_devices").Scan(&expiry)
		owner, ownerErr := data.credentialOwner(ctx, token, time.Now())
		_, expiredErr := data.credentialOwner(ctx, token, time.Unix(expiry, 0))
		closeErr := data.db.Close()
		if readErr != nil || ownerErr != nil || closeErr != nil || owner != "1" || !errors.Is(expiredErr, sql.ErrNoRows) {
			t.Fatalf("migrated link lookup = %q / %d, %v, %v, %v, %v", owner, expiry, readErr, ownerErr, expiredErr, closeErr)
		}
		if expiry < before.Add(legacyDeviceLinkGrace).Unix() || expiry > time.Now().Add(legacyDeviceLinkGrace).Unix() {
			t.Fatalf("unexpected legacy expiry: %d", expiry)
		}
		if firstExpiry != 0 && firstExpiry != expiry {
			t.Fatal("restart extended the existing link")
		}
		firstExpiry = expiry
	}
}

func TestDeviceAPIErrorsKeepCredentialsOutOfLogs(t *testing.T) {
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer data.db.Close()
	if err := data.registerChannels("10", map[string]bool{"20": true}); err != nil {
		t.Fatal(err)
	}
	token := issueTestDeviceLink(t, data, "1", time.Now())
	const privateDetail = "local request contained private detail"
	api := deviceAPI{
		store: data,
		channelsForUser: func(context.Context, string) ([]trackingChannel, error) {
			return nil, fmt.Errorf("%s: %s", privateDetail, token)
		},
	}.handler()
	var logged bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(original) })
	response := deviceRequest(t, api, "GET", "/channels", token, "", 500)
	if !strings.Contains(logged.String(), "list available channels") {
		t.Fatal("API did not log the failed operation")
	}
	for _, output := range []string{logged.String(), response.Body.String()} {
		if strings.Contains(output, privateDetail) || strings.Contains(output, token) {
			t.Fatal("the API disclosed private details")
		}
	}
	logged.Reset()
	if err := data.db.Close(); err != nil {
		t.Fatal(err)
	}
	deviceRequest(t, api, http.MethodGet, "/status", token, "", http.StatusForbidden)
	deviceRequest(t, api, http.MethodPost, "/pair", "", `{"code":"test"}`, http.StatusForbidden)
	if !strings.Contains(logged.String(), "check device credential failed") ||
		!strings.Contains(logged.String(), "check pairing code failed") || strings.Contains(logged.String(), token) {
		t.Fatal("credential lookup failures should be logged without credentials")
	}
}

func TestRestorePreservesXPWithoutRevivingRevokedLinks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	data, err := openStore(filepath.Join(dir, "current.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer data.db.Close()
	now := time.Now()
	if err := data.registerChannels("10", map[string]bool{"20": true}); err != nil {
		t.Fatal(err)
	}
	token := issueTestDeviceLink(t, data, "1", now)
	code, err := data.issueCode(ctx, "20", "1", "Player", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := data.updateCatalog(ctx, "1", []catalogEntry{{Key: "character", Name: "Player"}}, nil); err != nil {
		t.Fatal(err)
	}
	characters, err := data.characters(ctx, "1")
	if err != nil || len(characters) != 1 {
		t.Fatalf("test catalog = %v, %v", characters, err)
	}
	id := characters[0].ID
	if err := data.selectCharacters(ctx, "20", "1", []string{id}, id); err != nil {
		t.Fatal(err)
	}
	snapshot := xpSnapshot{SavedAt: now.Unix(), Level: 19, XP: 400, MaxXP: 1000, AddonVersion: "0.1.3", CaptureEvent: "PLAYER_XP_UPDATE", ClientVersion: "0.1.7"}
	if changed, err := data.saveXP(ctx, "1", id, snapshot, now, nil); err != nil || !changed {
		t.Fatalf("save test snapshot = %t, %v", changed, err)
	}
	restorePath := filepath.ToSlash(filepath.Join(dir, "restore.db"))
	if _, err := data.db.Exec("VACUUM INTO ?", restorePath); err != nil {
		t.Fatal(err)
	}
	if err := data.revokePCs(ctx, "1"); err != nil {
		t.Fatal(err)
	}

	// A restore intentionally invalidates all backed-up authentication state.
	restore, err := driver.Open(restorePath)
	if err != nil {
		t.Fatal(err)
	}
	var integrity string
	checkErr := restore.QueryRow("PRAGMA integrity_check").Scan(&integrity)
	_, authErr := restore.Exec("PRAGMA foreign_keys=ON; BEGIN; DELETE FROM linked_devices; DELETE FROM pairing_codes; COMMIT;")
	closeErr := restore.Close()
	if checkErr != nil || integrity != "ok" || authErr != nil || closeErr != nil {
		t.Fatalf("prepare restored database: %q, %v, %v, %v", integrity, checkErr, authErr, closeErr)
	}
	recovered, err := openStore(restorePath)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.db.Close()
	if _, err := recovered.credentialOwner(ctx, token, now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("restore revived a revoked device link: %v", err)
	}
	if _, err := recovered.pairingGrant(ctx, code, now); !errors.Is(err, errUnauthorized) {
		t.Fatalf("restore revived a revoked pairing code: %v", err)
	}
	var links int
	if err := recovered.db.QueryRow(`SELECT COUNT(*) FROM device_channel_links`).Scan(&links); err != nil || links != 0 {
		t.Fatalf("restored device scopes = %d, %v", links, err)
	}
	rows, err := recovered.roster(ctx, "20")
	if err != nil || len(rows) != 1 || !rows[0].Primary || rows[0].Level != 19 || rows[0].XP != 400 {
		t.Fatalf("restored roster = %v, %v", rows, err)
	}
	var addon, captureEvent, client string
	err = recovered.db.QueryRow(`SELECT addon_version, capture_event, client_version FROM latest_character_snapshots WHERE character_id = ?`, id).Scan(&addon, &captureEvent, &client)
	if err != nil || addon != snapshot.AddonVersion || captureEvent != snapshot.CaptureEvent || client != snapshot.ClientVersion {
		t.Fatalf("restored snapshot metadata = %q, %q, %q, %v", addon, captureEvent, client, err)
	}
}

func issueTestDeviceLink(t *testing.T, data *store, owner string, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	code, err := data.issueCode(ctx, "20", owner, "Player", now)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := data.pairingGrant(ctx, code, now)
	if err != nil {
		t.Fatal(err)
	}
	token, err := data.redeemCode(ctx, grant, "", now)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func deviceRequest(t *testing.T, handler http.Handler, method, path, token, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s: status %d, cache control %q, want %d and no-store", method, path, w.Code, w.Header().Get("Cache-Control"), want)
	}
	if (want == http.StatusNotFound || want == http.StatusForbidden) && w.Body.Len() != 0 {
		t.Fatalf("%s %s: denial returned a response body", method, path)
	}
	return w
}

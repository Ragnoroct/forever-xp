package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestReplaceSharedCharacter(t *testing.T) {
	ctx := context.Background()
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.db.Close() })
	if err := data.registerChannels("10", map[string]bool{"20": true, "21": true}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	pc := issueTestDeviceLink(t, data, "1", now)
	firstBoardPC := issueTestDeviceLink(t, data, "1", now)
	secondCode, err := data.issueCode(ctx, "21", "1", "Player", now)
	if err != nil {
		t.Fatal(err)
	}
	api := deviceAPI{
		store: data, refresh: func() {},
		channelsForUser: func(context.Context, string) ([]trackingChannel, error) {
			return []trackingChannel{{ID: "20"}, {ID: "21"}}, nil
		},
	}
	handler := api.handler()
	status := deviceRequest(t, handler, "GET", "/status", pc, "", http.StatusOK)
	if !strings.Contains(status.Body.String(), `"character_replacement":true`) {
		t.Fatal("status does not advertise character replacement")
	}
	deviceRequest(t, handler, "POST", "/channel-links", pc, fmt.Sprintf(`{"code":%q}`, secondCode), http.StatusOK)
	if err := data.updateCatalog(ctx, "1", []catalogEntry{
		{Key: "main", Name: "Main"}, {Key: "alt", Name: "Alt"},
		{Key: "first", Name: "First Replacement"}, {Key: "second", Name: "Second Replacement"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := data.updateCatalog(ctx, "2", []catalogEntry{{Key: "foreign", Name: "Foreign"}}, nil); err != nil {
		t.Fatal(err)
	}
	characters, err := data.characters(ctx, "1")
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]string, len(characters))
	for _, character := range characters {
		ids[character.Key] = character.ID
	}
	foreign, err := data.characters(ctx, "2")
	if err != nil || len(foreign) != 1 {
		t.Fatalf("query foreign catalog: %v, %v", foreign, err)
	}
	put := func(device, original, payload string, status int) {
		t.Helper()
		deviceRequest(t, handler, "PUT", "/characters/"+original+"/channel", device, payload, status)
	}
	replace := func(device, original, replacement, expected, destination string, status int) {
		t.Helper()
		put(device, original, fmt.Sprintf(`{"channel_id":%q,"replace_with_character_id":%q,"expected_channel_id":%q}`,
			destination, replacement, expected), status)
	}
	checkRoster := func(channel string, want map[string]bool) {
		t.Helper()
		rows, err := data.roster(ctx, channel)
		if err != nil || len(rows) != len(want) {
			t.Fatalf("board %s roster = %v, %v; want %v", channel, rows, err, want)
		}
		for _, row := range rows {
			primary, ok := want[row.CharacterID]
			if !ok || row.Primary != primary {
				t.Fatalf("board %s roster = %v; want %v", channel, rows, want)
			}
		}
	}
	main, alt, first, second := ids["main"], ids["alt"], ids["first"], ids["second"]
	put(pc, main, `{"channel_id":"20"}`, http.StatusNoContent)
	put(pc, alt, `{"channel_id":"20"}`, http.StatusNoContent)
	deviceRequest(t, handler, "PUT", "/characters/"+main+"/snapshot", pc,
		`{"saved_at":100,"level":18,"xp":400,"max_xp":1000}`, http.StatusNoContent)
	put(pc, main, fmt.Sprintf(`{"channel_id":"20","replace_with_character_id":%q}`, first), http.StatusBadRequest)
	replace(pc, main, main, "20", "20", http.StatusBadRequest)
	replace(pc, main, foreign[0].ID, "20", "20", http.StatusForbidden)
	replace(pc, main, alt, "20", "20", http.StatusConflict)
	replace(pc, main, first, "21", "20", http.StatusConflict)
	replace(firstBoardPC, main, first, "20", "21", http.StatusForbidden)
	checkRoster("20", map[string]bool{main: true, alt: false})
	checkRoster("21", nil)

	replace(pc, main, first, "20", "20", http.StatusNoContent)
	replace(pc, main, first, "20", "20", http.StatusNoContent)
	checkRoster("20", map[string]bool{first: true, alt: false})
	replace(pc, first, second, "20", "21", http.StatusNoContent)
	replace(pc, first, second, "20", "21", http.StatusNoContent)
	checkRoster("20", map[string]bool{alt: true})
	checkRoster("21", map[string]bool{second: true})
	// The caller can see the source board but cannot see that the candidate is already shared.
	replace(firstBoardPC, alt, second, "20", "20", http.StatusConflict)
	checkRoster("20", map[string]bool{alt: true})
	checkRoster("21", map[string]bool{second: true})

	device, err := data.credential(ctx, pc, now)
	if err != nil {
		t.Fatal(err)
	}
	_, staleAccess, err := api.liveChannels(ctx, device)
	if err != nil {
		t.Fatal(err)
	}
	deviceRequest(t, handler, "DELETE", "/channel-links/20", pc, "", http.StatusNoContent)
	if err := data.assignChannel(ctx, staleAccess, alt, "21", &characterReplacement{id: first, expectedChannel: "20"}); err != errForbidden {
		t.Fatalf("replacement with stale board access returned %v", err)
	}
	checkRoster("20", map[string]bool{alt: true})
	checkRoster("21", map[string]bool{second: true})
	put(pc, main, `{"channel_id":"21"}`, http.StatusNoContent)
	rows, err := data.roster(ctx, "21")
	if err != nil || len(rows) != 2 || rows[1].CharacterID != main || rows[1].XP != 400 {
		t.Fatalf("original character did not retain its XP after replacement: %v, %v", rows, err)
	}
}

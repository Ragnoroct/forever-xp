package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestDiscordLevelRangeKeepsCharacterShared(t *testing.T) {
	ctx := t.Context()
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer data.db.Close()
	channels := map[string]bool{"20": true, "21": true}
	if err := data.registerChannels("10", channels); err != nil {
		t.Fatal(err)
	}
	const low, high, other = "aaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccc"
	if _, err := data.db.Exec("INSERT INTO discord_boards VALUES ('20', '50')"); err != nil {
		t.Fatal(err)
	}
	if _, err := data.db.Exec(`
		INSERT INTO characters (owner_discord_user_id, character_id, game_character_key, display_name)
			VALUES ('30', ?, 'low', 'My Low'), ('31', ?, 'high', 'Other Player'), ('30', ?, 'other', 'Other Board')
	`, low, high, other); err != nil {
		t.Fatal(err)
	}
	if _, err := data.db.Exec(`INSERT INTO channel_character_links
		VALUES ('20', '30', ?, 1), ('20', '31', ?, 1), ('21', '30', ?, 1)`, low, high, other); err != nil {
		t.Fatal(err)
	}
	for _, save := range []struct {
		owner, character string
		level, xp        int
	}{{"30", low, 10, 50}, {"31", high, 14, 25}} {
		snapshot := xpSnapshot{SavedAt: 1, Level: save.level, XP: save.xp, MaxXP: 100}
		if _, err := data.saveXP(ctx, save.owner, save.character, snapshot, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
	}
	bot := trackerBot{store: data, guild: "10", channels: channels,
		refresh: make(chan struct{}, 1), lastBoard: make(map[string]boardState)}

	const oldControls = `[{"type":1,"components":[{"type":2,"style":2,"label":"Link Channel","custom_id":"xp:pair"},{"type":2,"style":2,"label":"Refresh levels","custom_id":"xp:gap"}]}]`
	boardComponents := json.RawMessage(oldControls)
	var response struct {
		Content    string
		Flags      discordgo.MessageFlags
		Components json.RawMessage
	}
	var edits int
	broker := brokerForTest(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20"):
			return testDiscordResponse(200, privateTestRoom), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20/messages/50"):
			return testDiscordResponse(200, fmt.Sprintf(`{"id":"50","channel_id":"20","author":{"id":"40"},"content":"## Forever XP\nRoster","components":%s}`, boardComponents)), nil
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/channels/20/messages/50"):
			edits++
			var edit struct{ Components json.RawMessage }
			if readDiscordMessage(t, r, &edit) == nil {
				t.Fatal("shared board edit did not include its chart")
			}
			boardComponents = edit.Components
			return testDiscordResponse(200, `{"id":"50","channel_id":"20","attachments":[{"filename":"forever-xp.png"}]}`), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/callback"):
			var payload struct{ Data json.RawMessage }
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			response.Content, response.Flags, response.Components = "", 0, nil
			if err := json.Unmarshal(payload.Data, &response); err != nil {
				t.Fatal(err)
			}
			return testDiscordResponse(204, ""), nil
		default:
			t.Fatalf("unexpected Discord request: %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})
	handler := broker.handler()
	client := brokerClient{key: broker.key, http: &http.Client{Transport: discordTransport(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		return recorder.Result(), nil
	})}}
	publish := func() boardPublication {
		t.Helper()
		board, err := bot.publish(ctx, client, "20", boardAutomatic, "")
		if err != nil {
			t.Fatal(err)
		}
		return board
	}
	interact := func(id, button string, values ...string) {
		t.Helper()
		event := &discordgo.Interaction{
			ID: id, AppID: "40", GuildID: "10", ChannelID: "20", Token: "fixture-" + id,
			Type:    discordgo.InteractionMessageComponent,
			Data:    discordgo.MessageComponentInteractionData{CustomID: button, Values: values},
			Member:  &discordgo.Member{User: &discordgo.User{ID: "30"}},
			Message: &discordgo.Message{Author: &discordgo.User{ID: "40"}},
		}
		broker.acceptEvent(ctx, gatewayInteraction{full: event, born: time.Now()})
		wait, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		delivery, err := client.call(wait, http.MethodGet, "/v1/events", nil)
		if err != nil || delivery.Event == nil {
			t.Fatalf("broker event for %s: %v", button, err)
		}
		bot.handle(ctx, client, delivery.Event)
		if response.Flags != discordgo.MessageFlagsEphemeral {
			t.Fatalf("level range reply sent flags %v", response.Flags)
		}
	}

	publish()
	if !strings.Contains(string(boardComponents), levelRangeButton) {
		t.Fatal("old board did not gain the Level range button")
	}
	interact("70", levelRangeButton)
	choices := string(response.Components)
	if !strings.Contains(choices, "exclude:"+low) || strings.Contains(choices, high) || strings.Contains(choices, other) {
		t.Fatalf("picker must only list the player's characters on this board: %s", choices)
	}
	for _, id := range []string{high, other} {
		if err := data.setLevelRangeExclusion(ctx, "20", "30", id, true); !errors.Is(err, errUntracked) {
			t.Fatalf("out-of-scope character was accepted: %v", err)
		}
	}
	interact("71", levelRangeSelect, "exclude:"+low)
	if !strings.Contains(response.Content, "excluded") || len(bot.refresh) != 1 {
		t.Fatalf("excluding did not acknowledge and queue refresh: %q", response.Content)
	}
	if err := data.setLevelRangeExclusion(ctx, "20", "30", low, true); err != nil {
		t.Fatalf("repeated exclusion failed: %v", err)
	}
	board := publish()
	if edits != 2 || !strings.Contains(board.content, "Excluded from level range · 50 / 100 XP") {
		t.Fatalf("changed board must still show exact XP: %q after %d edits", board.content, edits)
	}
	interact("72", levelRangeButton)
	if !strings.Contains(string(response.Components), "include:"+low) {
		t.Fatalf("excluded character must offer inclusion: %s", response.Components)
	}
	interact("73", levelRangeSelect, "include:"+low)
	rows, err := data.roster(ctx, "20")
	if err != nil || len(rows) != 2 || rows[0].ExcludeFromLevelRange || !strings.Contains(response.Content, "included") {
		t.Fatalf("including the character did not restore eligibility: %v, %v, %q", rows, err, response.Content)
	}
}

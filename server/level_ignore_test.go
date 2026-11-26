package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestDiscordLevelIgnoresThroughBroker(t *testing.T) {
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
	if _, err := data.db.Exec(`
		INSERT INTO discord_boards VALUES ('20', '50');
		INSERT INTO characters (owner_discord_user_id, character_id, game_character_key, display_name)
			VALUES ('31', 'a', 'a', 'Érin Run'), ('32', 'b', 'b', 'Climber'), ('32', 'c', 'c', 'Trail'),
				('33', 'd', 'd', 'Érin Runner'), ('34', 'e', 'e', 'Peer'), ('32', 'f', 'f', 'Other Board');
		INSERT INTO channel_character_links VALUES ('20', '31', 'a', 1), ('20', '32', 'b', 1), ('20', '32', 'c', 0),
			('20', '33', 'd', 1), ('20', '34', 'e', 1), ('21', '32', 'f', 1);
		INSERT INTO latest_character_snapshots (owner_discord_user_id, character_id, saved_at, received_at, level, xp, max_xp)
			VALUES ('31', 'a', 1, 1, 8, 50, 100), ('32', 'b', 1, 1, 18, 50, 100), ('32', 'c', 1, 1, 19, 50, 100),
				('33', 'd', 1, 1, 12, 25, 100), ('34', 'e', 1, 1, 13, 75, 100), ('32', 'f', 1, 1, 2, 0, 100);
	`); err != nil {
		t.Fatal(err)
	}
	bot := trackerBot{store: data, guild: "10", channels: channels,
		refresh: make(chan struct{}, 1), lastBoard: make(map[string]boardState)}
	var reply string
	broker := brokerForTest(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20"):
			return testDiscordResponse(200, privateTestRoom), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/21"):
			return testDiscordResponse(200, `{"id":"21","guild_id":"10","type":0}`), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/callback"):
			var response discordgo.InteractionResponse
			if err := json.NewDecoder(r.Body).Decode(&response); err != nil {
				t.Fatal(err)
			}
			mentions := response.Data.AllowedMentions
			if response.Data.Flags != discordgo.MessageFlagsEphemeral || mentions == nil ||
				len(mentions.Parse)+len(mentions.Users)+len(mentions.Roles) != 0 {
				t.Fatalf("ignore reply must be private and suppress mentions: %+v", response.Data)
			}
			reply = response.Data.Content
			return testDiscordResponse(204, ""), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20/messages/50"):
			return testDiscordResponse(200, `{"id":"50","channel_id":"20","author":{"id":"40"},"content":"## Forever XP\nRoster","components":[{"type":1,"components":[{"type":2,"style":2,"label":"Link Channel","custom_id":"xp:pair"},{"type":2,"style":2,"label":"Refresh levels","custom_id":"xp:gap"}]}]}`), nil
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/channels/20/messages/50"):
			var edit struct{ Content string }
			if readDiscordMessage(t, r, &edit) == nil {
				t.Fatal("board edit did not attach the chart")
			}
			return testDiscordResponse(200, `{"id":"50","attachments":[{"filename":"forever-xp.png"}]}`), nil
		default:
			t.Fatalf("unexpected Discord request %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})
	broker.cfg.channels = channels
	handler := broker.handler()
	client := brokerClient{key: broker.key, http: &http.Client{Transport: discordTransport(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		return recorder.Result(), nil
	})}}
	const manager = discordgo.PermissionManageChannels
	var nextID int = 70
	event := func(channel, subcommand string, permissions int64, value any) *discordgo.Interaction {
		nextID++
		data := discordgo.ApplicationCommandInteractionData{Name: ignoreCommand, TargetID: "discard",
			Resolved: &discordgo.ApplicationCommandInteractionDataResolved{Users: map[string]*discordgo.User{"32": {ID: "32", Username: "renamed-discord-account"}}}}
		sub := &discordgo.ApplicationCommandInteractionDataOption{Name: subcommand, Type: discordgo.ApplicationCommandOptionSubCommand}
		switch subcommand {
		case addCharacterIgnore, removeCharacterIgnore:
			sub.Options = []*discordgo.ApplicationCommandInteractionDataOption{{Name: "name", Type: discordgo.ApplicationCommandOptionString, Value: value}}
		case addPlayerIgnore, removePlayerIgnore:
			sub.Options = []*discordgo.ApplicationCommandInteractionDataOption{{Name: "user", Type: discordgo.ApplicationCommandOptionUser, Value: value}}
		case listLevelIgnores:
			if value != nil {
				sub.Options = []*discordgo.ApplicationCommandInteractionDataOption{{Name: "page", Type: discordgo.ApplicationCommandOptionInteger, Value: value}}
			}
		}
		data.Options = []*discordgo.ApplicationCommandInteractionDataOption{sub}
		return &discordgo.Interaction{
			ID: fmt.Sprint(nextID), AppID: "40", GuildID: "10", ChannelID: channel, Token: "private-fixture-token",
			Type: discordgo.InteractionApplicationCommand, Data: data,
			Member: &discordgo.Member{User: &discordgo.User{ID: "30"}, Permissions: permissions},
		}
	}
	interact := func(subcommand string, permissions int64, value any, expected string) {
		t.Helper()
		reply = ""
		broker.tokens = 16 // Simulate requests spaced out by time spent using the board.
		broker.acceptEvent(ctx, gatewayInteraction{full: event("20", subcommand, permissions, value), born: time.Now()})
		wait, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		delivery, err := client.call(wait, http.MethodGet, "/v1/events", nil)
		if err != nil || delivery.Event == nil {
			t.Fatalf("broker event for %s: %v", subcommand, err)
		}
		received := delivery.Event.ApplicationCommandData()
		if received.Resolved != nil || received.TargetID != "" || delivery.Event.Token != "" {
			t.Fatalf("broker leaked the full Discord payload: %+v", received)
		}
		bot.handle(ctx, client, delivery.Event)
		if !strings.Contains(reply, expected) {
			t.Fatalf("%s reply %q, want %q", subcommand, reply, expected)
		}
	}

	for _, bad := range []*discordgo.Interaction{
		event("20", addPlayerIgnore, manager, "renamed-discord-account"),
		event("20", addCharacterIgnore, manager, strings.Repeat("x", maxCharacterName+1)),
		event("20", listLevelIgnores, manager, 1.5),
		event("20", "unsupported", manager, nil),
		event("21", addPlayerIgnore, manager, "32"),
		event("22", addPlayerIgnore, manager, "32"),
	} {
		broker.acceptEvent(ctx, gatewayInteraction{full: bad, born: time.Now()})
		if broker.getInteraction(bad.ID) != nil {
			t.Fatalf("broker accepted malformed or out-of-scope interaction %+v", bad)
		}
	}
	interact(addPlayerIgnore, 0, "32", "Manage Channels")
	interact(listLevelIgnores, manager, nil, "no level gap ignore rules")
	interact(addCharacterIgnore, manager, "  érin Run  ", "is now ignored")
	interact(addCharacterIgnore, manager, "ÉRIN RUN", "already has a level gap ignore rule")
	interact(addPlayerIgnore, discordgo.PermissionAdministrator, "32", "is now ignored")
	interact(listLevelIgnores, manager, 1.0, "Discord user <@32>")
	if !strings.Contains(reply, "Character **érin Run**") || len(bot.refresh) != 1 {
		t.Fatalf("rule list or refresh after adding: %q", reply)
	}

	other, err := data.roster(ctx, "21")
	if err != nil || len(other) != 1 || other[0].IgnoreLevelGap {
		t.Fatalf("Discord rule affected the other board: %v, %v", other, err)
	}
	entries, err := data.roster(ctx, "20")
	if err != nil || len(entries) != 5 {
		t.Fatalf("board lost characters: %v, %v", entries, err)
	}
	chart := prepareLevelChart(entries)
	low, high := chart.rangeBounds()
	if low != 122.5 || high != 142.5 || chart.minLevel != 80 || chart.maxLevel != 200 {
		t.Fatalf("range %.1f to %.1f on %.1f to %.1f axis", low, high, chart.minLevel, chart.maxLevel)
	}
	for _, row := range chart.rows {
		ignored := row.CharacterID == "a" || row.User == "32"
		if row.IgnoreLevelGap != ignored || (chart.differenceLabel(row) == "—") != ignored {
			t.Fatalf("wrong ignore or difference for %s: %t, %s", row.Name, row.IgnoreLevelGap, chart.differenceLabel(row))
		}
	}
	party := measureParty(entries)
	if party.lowest != 122.5 || party.highest != 137.5 || party.partyKey != "fractional:33/d,34/e" {
		t.Fatalf("catch-up includes ignored characters: %+v", party)
	}
	board, err := bot.publish(ctx, client, "20", boardAutomatic, "")
	if err != nil || len(board.graphic) == 0 || !strings.Contains(board.content, "Ignored for level gap · 50 / 100 XP") ||
		strings.Count(board.content, "Ignored for level gap") != 3 || !strings.Contains(board.content, "**Trail**") {
		t.Fatalf("expected ignored characters and their XP to stay on the shared board: %s, %v", board.content, err)
	}

	interact(removeCharacterIgnore, manager, "ÉRIN RUN", "Removed the level gap ignore rule")
	interact(removePlayerIgnore, manager, "32", "Removed the level gap ignore rule")
	interact(listLevelIgnores, manager, nil, "no level gap ignore rules")
	entries, err = data.roster(ctx, "20")
	if err != nil {
		t.Fatal(err)
	}
	chart = prepareLevelChart(entries)
	low, high = chart.rangeBounds()
	if low != 85 || high != 105 || chart.differenceLabel(chart.rows[0]) != "0 lvl" || measureParty(entries).highest != 185 {
		t.Fatal("removing the rules did not restore the original level gap")
	}
}

func TestBoardLevelIgnoresPersistAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tracker.db")
	open := func() *store {
		t.Helper()
		data, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	ctx := t.Context()
	data := open()
	defer data.db.Close()
	if err := data.registerChannels("10", map[string]bool{"20": true}); err != nil {
		t.Fatal(err)
	}
	// Reproduce the previous version’s schema, which did not have this table.
	if _, err := data.db.Exec("DROP TABLE discord_level_ignores"); err != nil {
		t.Fatal(err)
	}
	if err := data.db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded := open()
	defer upgraded.db.Close()
	var version int
	if err := upgraded.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 4 {
		t.Fatalf("additive upgrade must keep schema version 4 for rollback: %d, %v", version, err)
	}
	for _, rule := range []levelIgnoreRule{{kind: "character", value: "Scout"}, {kind: "player", value: "32"}} {
		changed, err := upgraded.changeLevelIgnore(ctx, "20", rule, true)
		if err != nil || !changed {
			t.Fatalf("save ignore rule: %t, %v", changed, err)
		}
	}
	if err := upgraded.db.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := open()
	defer restarted.db.Close()
	rules, err := restarted.levelIgnores(ctx, "20", 1)
	if err != nil || len(rules) != 2 || rules[0].value != "Scout" || rules[1].value != "32" {
		t.Fatalf("reopened rules = %v, %v", rules, err)
	}
}

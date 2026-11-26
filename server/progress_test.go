package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestPartyProgressBoardAndMilestones(t *testing.T) {
	ctx := context.Background()
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer data.db.Close()
	channels := map[string]bool{"20": true}
	if err := data.registerChannels("10", channels); err != nil {
		t.Fatal(err)
	}
	if _, err := data.db.Exec(`
		INSERT INTO discord_boards VALUES ('20', '40');
		INSERT INTO characters (owner_discord_user_id, character_id, game_character_key, display_name) VALUES ('1', 'leader', 'leader', 'Leader'),
			('2', 'lowest', 'lowest', 'Lowest'), ('2', 'alt', 'alt', 'Alt');
		INSERT INTO channel_character_links VALUES ('20', '1', 'leader', 1),
			('20', '2', 'lowest', 1), ('20', '2', 'alt', 0);
	`); err != nil {
		t.Fatal(err)
	}
	newBot := func() trackerBot {
		return trackerBot{store: data, guild: "10", channels: channels, lastBoard: make(map[string]boardState)}
	}
	bot := newBot()
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	var board string
	var alerts []string
	var nonces []string
	private, failAlert := true, false
	session.Client = &http.Client{Transport: discordTransport(func(r *http.Request) (*http.Response, error) {
		const message = `{"id":"40","channel_id":"20"}`
		body := message
		switch r.Method {
		case http.MethodGet:
			body = `{"id":"20","guild_id":"10","type":0}`
			if private {
				body = `{"id":"20","guild_id":"10","type":0,"permission_overwrites":[{"id":"10","type":0,"deny":"1024"}]}`
			}
		case http.MethodPatch:
			var edit struct{ Content string }
			readDiscordMessage(t, r, &edit)
			board = edit.Content
		case http.MethodPost:
			if !private {
				t.Fatal("alert posted in a public channel")
			}
			var alert struct {
				Content      string
				Nonce        string
				EnforceNonce bool                              `json:"enforce_nonce"`
				Mentions     *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&alert); err != nil {
				t.Fatal(err)
			}
			if !alert.EnforceNonce || alert.Nonce == "" || alert.Mentions == nil || len(alert.Mentions.Parse) != 0 {
				t.Fatalf("unsafe milestone payload: %+v", alert)
			}
			nonces = append(nonces, alert.Nonce)
			if failAlert {
				return nil, errors.New("fixture transport cut out")
			}
			alerts = append(alerts, alert.Content)
		default:
			t.Fatalf("unexpected request: %s", r.Method)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	save := func(owner, character string, level, xp int, savedAt int64) {
		t.Helper()
		snapshot := xpSnapshot{SavedAt: savedAt, Level: level, XP: xp, MaxXP: 100}
		if changed, err := data.saveXP(ctx, owner, character, snapshot, time.Now(), nil); err != nil || !changed {
			t.Fatalf("save %s: changed=%v, err=%v", character, changed, err)
		}
	}
	publish := func(want string, posts int) {
		t.Helper()
		if _, err := bot.publish(ctx, testDiscord(&bot, session), "20", boardAutomatic, ""); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(board, want) || strings.Contains(board, "Catch-up needed") ||
			strings.Contains(board, "Within range") || strings.Contains(board, "Hold at") || len(alerts) != posts {
			t.Fatalf("want board containing %q and %d posts; got %q, %v", want, posts, board, alerts)
		}
	}
	save("1", "leader", 20, 40, 100)
	save("2", "alt", 40, 40, 100)
	publish("Waiting for first WoW save", 0)
	if _, err := data.db.Exec(`UPDATE discord_party_progress SET party_key = '1/leader,2/lowest', catch_up = 1 WHERE discord_channel_id = '20'`); err != nil {
		t.Fatal(err)
	}
	save("2", "lowest", 18, 40, 100)
	publish("**Lowest** · Lv 18", 0)
	if strings.Index(board, "**Lowest**") > strings.Index(board, "**Leader**") ||
		!strings.Contains(board, "**Lowest** · Lv 18 · **40.0% XP**\n-# <@2> · 40 / 100 XP · Saved <t:100:R>") ||
		!strings.Contains(board, "### Alts\n**Alt** · Lv 40") {
		t.Fatalf("board did not show sorted progress: %q", board)
	}
	save("1", "leader", 20, 50, 101)
	publish("**Leader** · Lv 20 · **50.0% XP**", 0)
	save("1", "leader", 22, 40, 102)
	publish("**Leader** · Lv 22", 0)
	save("2", "lowest", 20, 39, 103)
	publish("**Lowest** · Lv 20 · **39.0% XP**", 0)
	save("2", "lowest", 20, 40, 104)
	failAlert = true
	if _, err := bot.publish(ctx, testDiscord(&bot, session), "20", boardAutomatic, ""); err == nil {
		t.Fatal("failed alert send was silently ignored")
	}
	private, failAlert = false, false
	if _, err := bot.publish(ctx, testDiscord(&bot, session), "20", boardAutomatic, ""); !errors.Is(err, errPublicChannel) {
		t.Fatalf("pending alert after channel became public: %v", err)
	}
	private = true
	publish("**Lowest** · Lv 20 · **40.0% XP**", 1)
	if len(nonces) != 2 || nonces[0] != nonces[1] ||
		!strings.Contains(alerts[0], "Party levels are within two of each other again (20.4–22.4).") ||
		!strings.Contains(alerts[0], "/10/20/40") {
		t.Fatalf("return milestone or retry key is wrong: %v, %v", alerts, nonces)
	}
	bot = newBot()
	publish("**Leader** · Lv 22", 1)
	save("2", "lowest", 20, 50, 105)
	publish("**Lowest** · Lv 20 · **50.0% XP**", 1)
	if err := data.selectCharacters(ctx, "20", "2", []string{"alt", "lowest"}, "alt"); err != nil {
		t.Fatal(err)
	}
	publish("**Alt** · Lv 40", 1)
}

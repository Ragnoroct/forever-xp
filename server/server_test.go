package main

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/ncruces/go-sqlite3/driver"
)

type discordTransport func(*http.Request) (*http.Response, error)

func (f discordTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDeviceStatusRequiresDevice(t *testing.T) {
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.db.Close() })
	if err := data.registerChannels("10", map[string]bool{"20": true}); err != nil {
		t.Fatal(err)
	}
	api := deviceAPI{store: data}.handler()
	deviceRequest(t, api, http.MethodGet, "/status", "", "", http.StatusNotFound)
	credential := issueTestDeviceLink(t, data, "1", time.Now())
	status := deviceRequest(t, api, http.MethodGet, "/status", credential, "", http.StatusOK)
	if status.Code != http.StatusOK || status.Header().Get("Cache-Control") != "no-store" ||
		status.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected status response: %d, %v", status.Code, status.Header())
	}
	want := map[string]any{
		"service": "forever-xp", "api_version": float64(1),
		"channel_linking": true, "character_replacement": true,
	}
	var reply map[string]any
	if err := json.NewDecoder(status.Body).Decode(&reply); err != nil || !reflect.DeepEqual(reply, want) {
		t.Fatalf("unexpected status reply: %+v, %v", reply, err)
	}
}

func readDiscordMessage(t *testing.T, r *http.Request, payload any) image.Image {
	t.Helper()
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err := json.NewDecoder(r.Body).Decode(payload); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	var graphic image.Image
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return graphic
		}
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case part.FormName() == "payload_json":
			err = json.NewDecoder(part).Decode(payload)
		case part.FileName() == progressImageName:
			graphic, err = png.Decode(part)
		default:
			t.Fatalf("unexpected Discord upload: %s", part.FormName())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestDiscordPairSelectionAndSnapshot(t *testing.T) {
	ctx := context.Background()
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer data.db.Close()
	channels, players := map[string]bool{"20": true, "21": true}, map[string]bool{"1": true, "2": true}
	if err := data.registerChannels("10", channels); err != nil {
		t.Fatal(err)
	}
	bot := trackerBot{store: data, guild: "10", channels: channels, players: players, refresh: make(chan struct{}, 1)}
	makeAPI := func(allowed map[string]bool) http.Handler {
		return deviceAPI{
			store: data, players: allowed, refresh: bot.queueRefresh,
			channelsForUser: func(_ context.Context, owner string) ([]trackingChannel, error) {
				if owner == "1" {
					return []trackingChannel{{ID: "20", Name: "weeknight"}, {ID: "21", Name: "weekend"}}, nil
				}
				if owner == "3" && allowed == nil {
					return []trackingChannel{{ID: "20", Name: "weeknight"}}, nil
				}
				return []trackingChannel{}, nil
			},
		}.handler()
	}
	api := makeAPI(players)
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Data struct {
			Content         string
			Flags           int
			Components      json.RawMessage
			AllowedMentions *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
		}
	}
	denyEveryone := true
	session.Client = &http.Client{Transport: discordTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && (strings.HasSuffix(r.URL.Path, "/channels/20") || strings.HasSuffix(r.URL.Path, "/channels/21")) {
			channel := r.URL.Path[len(r.URL.Path)-2:]
			body := `{"id":"` + channel + `","guild_id":"10","type":0}`
			if denyEveryone {
				body = `{"id":"` + channel + `","guild_id":"10","type":0,"permission_overwrites":[{"id":"10","type":0,"allow":"0","deny":"1024"}]}`
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if !strings.HasSuffix(r.URL.Path, "/callback") {
			t.Fatalf("unexpected Discord request: %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 204, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	action := func(user, channel, id string, values ...string) string {
		t.Helper()
		reply.Data.Content, reply.Data.Flags = "", 0
		reply.Data.Components = nil
		bot.handle(ctx, testDiscord(&bot, session), &discordgo.Interaction{
			ID: "30", Token: "fixture", GuildID: "10", ChannelID: channel, Type: discordgo.InteractionMessageComponent,
			Message: &discordgo.Message{ID: "40"},
			Data:    discordgo.MessageComponentInteractionData{CustomID: id, Values: values},
			Member:  &discordgo.Member{Nick: "Nickname " + user, User: &discordgo.User{ID: user, Username: "player-" + user}},
		})
		if reply.Data.Flags != int(discordgo.MessageFlagsEphemeral) {
			t.Fatalf("reply was not private: %+v", reply.Data)
		}
		return reply.Data.Content
	}
	request := func(method, path, token, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, status, rec.Body.String())
		}
		return rec.Body.String()
	}

	codePattern := regexp.MustCompile(`[A-Z2-7]{16}`)
	if codePattern.MatchString(action("3", "20", "xp:pair")) || codePattern.MatchString(action("1", "99", "xp:pair")) {
		t.Fatal("disallowed interaction issued a code")
	}
	pairingReply := action("1", "20", "xp:pair")
	code := codePattern.FindString(pairingReply)
	var expiresAt int64
	if err := data.db.QueryRow(`SELECT expires_at FROM pairing_codes WHERE owner_discord_user_id = '1' AND discord_channel_id = '20'`).Scan(&expiresAt); err != nil {
		t.Fatal(err)
	}
	if code == "" || !strings.HasPrefix(pairingReply, "## Link your PC to <#20>") ||
		!strings.Contains(pairingReply, "\n```\n"+code+"\n```\n") ||
		!strings.Contains(pairingReply, "**Forever XP Setup → Channel Links**") ||
		!strings.Contains(pairingReply, fmt.Sprintf("Expires <t:%d:R>", expiresAt)) {
		t.Fatal("pairing reply did not direct the player to Windows setup")
	}
	if controls := string(reply.Data.Components); !strings.Contains(controls, `"label":"PC links"`) || !strings.Contains(controls, pcLinksButton) ||
		strings.Contains(controls, legacyRevokeButton) || reply.Data.AllowedMentions == nil || len(reply.Data.AllowedMentions.Parse) != 0 {
		t.Fatal("pairing reply did not use quiet PC links controls and suppress mentions")
	}
	var paired struct {
		DeviceToken string `json:"device_token"`
		Username    string `json:"discord_username"`
		Channel     string `json:"channel_id"`
	}
	pairBody := `{"code":"` + strings.ToLower(code) + `"}`
	if err := json.Unmarshal([]byte(request("POST", "/pair", "", pairBody, 200)), &paired); err != nil ||
		paired.DeviceToken == "" || paired.Username != "Nickname 1" || paired.Channel != "20" {
		t.Fatalf("expected device token, Discord display name, and issuing board: %v", err)
	}
	request("POST", "/pair", "", pairBody, 404)
	token := paired.DeviceToken
	request("PUT", "/characters", token, `[{"game_key":"mage","display_name":"Mage"},{"game_key":"warrior","display_name":"Warrior"}]`, 204)
	characters, err := data.characters(ctx, "1")
	if err != nil || len(characters) != 2 {
		t.Fatalf("catalog = %v, %v", characters, err)
	}
	mage, warrior := characters[0].ID, characters[1].ID
	action("1", "20", "xp:choose")
	if !strings.Contains(string(reply.Data.Components), warrior) || !strings.Contains(string(reply.Data.Components), mage) {
		t.Fatal("the picker did not show both characters from the linked PC")
	}
	if message := action("2", "20", "xp:choose"); !strings.Contains(message, "No characters from your PC yet") ||
		strings.Contains(string(reply.Data.Components), warrior) || strings.Contains(string(reply.Data.Components), mage) {
		t.Fatal("the picker showed characters to a different user")
	}
	snapshot := `{"saved_at":100,"level":18,"xp":400,"max_xp":1000}`
	request("PUT", "/characters/"+warrior+"/snapshot", token, snapshot, 403)
	if !strings.Contains(action("2", "20", "xp:select", warrior), "could not save") {
		t.Fatal("a different Discord user was allowed to pick this character")
	}
	selection := func(id string) string { return `{"character_ids":["` + id + `"],"primary_character_id":"` + id + `"}` }
	request("PUT", "/channels/99/selection", token, selection(warrior), 403)
	request("PUT", "/channels/20/selection", token, selection("missing"), 403)
	request("PUT", "/channels/20/selection", token, selection(mage), 204)
	request("PUT", "/channels/21/selection", token, selection(warrior), 403)
	secondCode := codePattern.FindString(action("1", "21", "xp:pair"))
	if secondCode == "" {
		t.Fatal("expected a code from the second channel")
	}
	request("POST", "/channel-links", token, `{"code":"`+secondCode+`"}`, 200)
	request("PUT", "/channels/21/selection", token, selection(warrior), 204)
	if choices := request("GET", "/channels", token, "", 200); !strings.Contains(choices, `"primary_character_id":"`+warrior+`"`) {
		t.Fatalf("channel list did not include the saved selection: %s", choices)
	}
	request("PUT", "/characters/"+warrior+"/snapshot", token, snapshot, 204)
	request("PUT", "/characters/"+warrior+"/snapshot", token,
		`{"saved_at":101,"level":18,"xp":500,"max_xp":1000,"addon_version":"0.1.3","capture_event":"PLAYER_XP_UPDATE","client_version":"0.1.5"}`, 204)
	request("PUT", "/characters/"+warrior+"/snapshot", token, snapshot, 204)
	request("PUT", "/characters/"+warrior+"/snapshot", token,
		`{"saved_at":102,"level":19,"xp":0,"max_xp":1200,"capture_event":"PLAYER_LEVEL_UP"}`, 400)
	var savedAt, receivedAt int64
	var addon, event, client, server string
	err = data.db.QueryRow(`
		SELECT saved_at, received_at, addon_version, capture_event, client_version, server_version
		FROM latest_character_snapshots WHERE character_id = ?`, warrior).
		Scan(&savedAt, &receivedAt, &addon, &event, &client, &server)
	if err != nil || savedAt != 101 || receivedAt < savedAt || addon != "0.1.3" || event != "PLAYER_XP_UPDATE" || client != "0.1.5" || server != serverVersion {
		t.Fatalf("stored snapshot metadata = %d %d %q %q %q %q, %v", savedAt, receivedAt, addon, event, client, server, err)
	}
	request("PUT", "/characters/"+mage+"/channel", token, `{"channel_id":"21"}`, 204)
	rows, err := data.roster(ctx, "21")
	if err != nil || len(rows) != 2 || rows[0].Name != "Warrior" || !rows[0].Primary || rows[0].Level != 18 {
		t.Fatalf("other channel roster = %v, %v", rows, err)
	}
	rows, err = data.roster(ctx, "20")
	if err != nil || len(rows) != 0 {
		t.Fatalf("cleared roster = %v, %v", rows, err)
	}

	expired, err := data.issueCode(ctx, "20", "2", "friend", time.Now().Add(-11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	request("POST", "/pair", "", `{"code":"`+expired+`"}`, 404)
	confirmation := action("1", "21", legacyRevokeButton)
	if !strings.Contains(confirmation, "stops sync on every PC") || !strings.Contains(string(reply.Data.Components), disconnectPCsButton) {
		t.Fatal("opening PC links did not ask for confirmation")
	}
	request("GET", "/characters", token, "", 200)
	denyEveryone = false
	if message := action("1", "21", disconnectPCsButton); !strings.Contains(message, "needs a private Discord channel") {
		t.Fatal("PC link confirmation was allowed in a public channel")
	}
	request("GET", "/characters", token, "", 200)
	denyEveryone = true
	action("1", "21", disconnectPCsButton)
	request("GET", "/characters", token, "", 404)

	bot.players = nil
	api = makeAPI(nil)
	denyEveryone = false
	if codePattern.MatchString(action("3", "20", "xp:pair")) {
		t.Fatal("a player received a pairing code in a public channel")
	}
	denyEveryone = true
	code = codePattern.FindString(action("3", "20", "xp:pair"))
	if code == "" {
		t.Fatal("a player in the private channel did not receive a code without a configured user ID")
	}
	pairBody = `{"code":"` + code + `"}`
	if paired := request("POST", "/pair", "", pairBody, 200); !strings.Contains(paired, `"discord_username":"Nickname 3"`) {
		t.Fatal("pairing did not use the Discord interaction's account")
	}
}

func TestUpgradeExistingSnapshotDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pilot.db")
	legacy, err := driver.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(schema + `
		INSERT INTO characters VALUES ('50', 'main', 'main', 'Feyre Example');
		INSERT INTO latest_character_snapshots VALUES ('50', 'main', 100, 101, 28, 27639, 41400);
	`)
	closeErr := legacy.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("create legacy database: %v, %v", err, closeErr)
	}
	for range 2 {
		data, err := openStore(path)
		if err != nil {
			t.Fatal(err)
		}
		var savedAt, receivedAt, level, xp, maxXP int64
		var addon, event, client, server string
		err = data.db.QueryRow(`
			SELECT saved_at, received_at, level, xp, max_xp, addon_version, capture_event, client_version, server_version
			FROM latest_character_snapshots WHERE character_id = 'main'`).
			Scan(&savedAt, &receivedAt, &level, &xp, &maxXP, &addon, &event, &client, &server)
		closeErr := data.db.Close()
		if err != nil || closeErr != nil || savedAt != 100 || receivedAt != 101 || level != 28 || xp != 27639 || maxXP != 41400 ||
			addon != "" || event != "" || client != "" || server != "" {
			t.Fatalf("legacy snapshot after migration = %d %d %d %d/%d %q %q %q %q, %v, %v",
				savedAt, receivedAt, level, xp, maxXP, addon, event, client, server, err, closeErr)
		}
	}
}

func TestBoardPublishesOnlyInPrivateChannel(t *testing.T) {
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
		INSERT INTO characters (owner_discord_user_id, character_id, game_character_key, display_name)
			VALUES ('50', 'main', 'main', 'Feyre Example'), ('51', 'main', 'main', 'Mira Ember');
		INSERT INTO channel_character_links VALUES ('20', '50', 'main', 1), ('20', '51', 'main', 1);
		INSERT INTO latest_character_snapshots (owner_discord_user_id, character_id, saved_at, received_at, level, xp, max_xp)
		VALUES ('50', 'main', 100, 100, 28, 27639, 41400), ('51', 'main', 100, 100, 25, 20, 100);
	`); err != nil {
		t.Fatal(err)
	}
	bot := trackerBot{store: data, guild: "10", channels: channels, lastBoard: make(map[string]boardState)}
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	private := false
	var sent, edited int
	var deferred, deferredUpdate bool
	var deleted bool
	var boardContent string
	var boardGraphic, replyGraphic image.Image
	var confirmation struct {
		Content     string
		Attachments []*discordgo.MessageAttachment
		Components  []struct {
			Components []discordgo.Button
		}
	}
	session.Client = &http.Client{Transport: discordTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/callback"):
			var ack discordgo.InteractionResponse
			if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
				t.Fatal(err)
			}
			deferred = ack.Type == discordgo.InteractionResponseDeferredChannelMessageWithSource &&
				ack.Data != nil && ack.Data.Flags&discordgo.MessageFlagsEphemeral != 0
			deferredUpdate = ack.Type == discordgo.InteractionResponseDeferredMessageUpdate && ack.Data == nil
			return &http.Response{StatusCode: 204, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		case r.Method == "PATCH" && strings.HasSuffix(r.URL.Path, "/messages/@original"):
			confirmation.Components, confirmation.Attachments = nil, nil
			replyGraphic = readDiscordMessage(t, r, &confirmation)
			body = `{"id":"41","channel_id":"20"}`
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/channels/20"):
			body = `{"id":"20","guild_id":"10","type":0}`
			if private {
				body = `{"id":"20","guild_id":"10","type":0,"permission_overwrites":[{"id":"10","type":0,"allow":"0","deny":"1024"}]}`
			}
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/channels/20/messages"):
			sent++
			var posted struct{ Content string }
			if graphic := readDiscordMessage(t, r, &posted); graphic == nil {
				t.Fatal("new board was missing its chart")
			}
			body = `{"id":"40","channel_id":"20"}`
			if deleted {
				body = `{"id":"42","channel_id":"20"}`
			}
		case r.Method == "PATCH" && strings.HasSuffix(r.URL.Path, "/channels/20/messages/40"):
			if deleted {
				return &http.Response{StatusCode: 404, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"code":10008,"message":"Unknown Message"}`))}, nil
			}
			edited++
			var edit struct {
				Content     string
				Attachments []*discordgo.MessageAttachment
				Components  []struct {
					Components []discordgo.Button
				}
			}
			boardGraphic = readDiscordMessage(t, r, &edit)
			if boardGraphic == nil || len(edit.Attachments) != 1 ||
				edit.Attachments[0].ID != "0" || edit.Attachments[0].Filename != progressImageName {
				t.Fatal("board edit did not replace the chart")
			}
			if len(edit.Components) != 1 || len(edit.Components[0].Components) != 3 ||
				edit.Components[0].Components[1].Label != "Refresh levels" || edit.Components[0].Components[2].Label != "Level range" {
				t.Fatal("board is missing the Refresh levels or Level range button")
			}
			boardContent = edit.Content
			body = `{"id":"40","channel_id":"20"}`
		default:
			t.Fatalf("unexpected Discord request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	if _, err := bot.publish(ctx, testDiscord(&bot, session), "20", boardSetup, ""); err != errPublicChannel || sent != 0 {
		t.Fatalf("public channel publish = %v, posts = %d", err, sent)
	}
	private = true
	command := func(name string, permissions int64) {
		t.Helper()
		bot.handle(ctx, testDiscord(&bot, session), &discordgo.Interaction{
			ID: "30", AppID: "31", Token: "fixture", GuildID: "10", ChannelID: "20",
			Type: discordgo.InteractionApplicationCommand, Data: discordgo.ApplicationCommandInteractionData{Name: name},
			Member: &discordgo.Member{User: &discordgo.User{ID: "50"}, Permissions: permissions},
		})
	}
	command(refreshCommand, 0)
	if sent != 0 || !strings.Contains(confirmation.Content, "Ask a channel manager") {
		t.Fatalf("refresh created a board before setup: %d posts, %q", sent, confirmation.Content)
	}
	command(boardCommand, discordgo.PermissionManageChannels)
	command(boardCommand, discordgo.PermissionManageChannels)
	if sent != 1 || edited != 1 {
		t.Fatalf("expected one posted board and one edit, got %d posts and %d edits", sent, edited)
	}
	if !strings.Contains(confirmation.Content, "https://discord.com/channels/10/20/40") {
		t.Fatalf("setup did not link to the saved board: %q", confirmation.Content)
	}
	command(refreshCommand, 0)
	if !deferred || sent != 1 || edited != 2 || confirmation.Content != boardContent ||
		!reflect.DeepEqual(replyGraphic, boardGraphic) || len(confirmation.Attachments) != 1 ||
		strings.Contains(confirmation.Content, "Catch-up needed") || strings.Contains(boardContent, " · You") ||
		!strings.Contains(boardContent, "27,639 / 41,400 XP") ||
		len(confirmation.Components) != 1 || len(confirmation.Components[0].Components) != 2 ||
		confirmation.Components[0].Components[0].URL != "https://discord.com/channels/10/20/40" ||
		confirmation.Components[0].Components[1].CustomID != refreshButtonID {
		t.Fatalf("refresh did not update the existing board and show it privately: %d posts, %d edits, %+v", sent, edited, confirmation)
	}
	button := &discordgo.Interaction{
		ID: "32", AppID: "31", Token: "fixture", GuildID: "10", ChannelID: "20",
		Type: discordgo.InteractionMessageComponent, Data: discordgo.MessageComponentInteractionData{CustomID: refreshButtonID},
		Member:  &discordgo.Member{User: &discordgo.User{ID: "51"}},
		Message: &discordgo.Message{ID: "40", Author: &discordgo.User{ID: "31"}},
	}
	bot.handle(ctx, testDiscord(&bot, session), button)
	if !deferred || edited != 3 || confirmation.Content != boardContent || !reflect.DeepEqual(replyGraphic, boardGraphic) {
		t.Fatalf("refresh button did not show the same chart to the second player: %+v", confirmation)
	}
	button.ID = "33"
	button.Message = &discordgo.Message{ID: "41", Author: &discordgo.User{ID: "31"}, Flags: discordgo.MessageFlagsEphemeral}
	bot.handle(ctx, testDiscord(&bot, session), button)
	if !deferredUpdate || edited != 4 || confirmation.Content != boardContent || !reflect.DeepEqual(replyGraphic, boardGraphic) {
		t.Fatalf("private refresh did not update the same reply: %+v", confirmation)
	}
	private = false
	command(refreshCommand, 0)
	if edited != 4 || !strings.Contains(confirmation.Content, "needs a private Discord channel") || len(confirmation.Components) != 0 {
		t.Fatalf("refresh disclosed progress in a public channel: %+v", confirmation)
	}
	button.ID = "34"
	bot.handle(ctx, testDiscord(&bot, session), button)
	if !deferredUpdate || edited != 4 || !strings.Contains(confirmation.Content, "needs a private Discord channel") ||
		confirmation.Attachments == nil || len(confirmation.Attachments) != 0 ||
		len(confirmation.Components) != 1 || len(confirmation.Components[0].Components) != 1 ||
		confirmation.Components[0].Components[0].CustomID != refreshButtonID {
		t.Fatalf("failed private refresh did not clear the stale preview and allow retry: %+v", confirmation)
	}
	private, deleted = true, true
	command(refreshCommand, 0)
	if sent != 1 || !strings.Contains(confirmation.Content, "Ask a channel manager") {
		t.Fatalf("refresh recreated a deleted board without setup: %d posts, %q", sent, confirmation.Content)
	}
	var key string
	if err := data.db.QueryRowContext(ctx, "SELECT party_key FROM discord_party_progress WHERE discord_channel_id = '20'").Scan(&key); err != nil {
		t.Fatalf("deleted message discarded the catch-up baseline: %v", err)
	}
	command(boardCommand, discordgo.PermissionManageChannels)
	if sent != 2 || !strings.Contains(confirmation.Content, "https://discord.com/channels/10/20/42") {
		t.Fatalf("manager setup did not restore the deleted board: %d posts, %q", sent, confirmation.Content)
	}
}

func TestMissingDiscordAccessGivesTargetedInstallLink(t *testing.T) {
	denied := &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusForbidden}}
	message := commandRegistrationError(denied, "200", "100", linkCommand).Error()
	link := regexp.MustCompile(`https://[^\s]+`).FindString(message)
	invite, err := url.Parse(link)
	if err != nil || invite.Host != "discord.com" || invite.Path != "/oauth2/authorize" {
		t.Fatalf("install link = %q, %v", link, err)
	}
	query := invite.Query()
	if query.Get("client_id") != "200" || query.Get("guild_id") != "100" ||
		query.Get("disable_guild_select") != "true" || query.Get("scope") != "bot applications.commands" ||
		query.Get("permissions") != "0" {
		t.Fatalf("unexpected install parameters %v", query)
	}
}

func TestChannelPickerChecksDiscordMembership(t *testing.T) {
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatal(err)
	}
	session.Client = &http.Client{Transport: discordTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.HasSuffix(r.URL.Path, "/guilds/10/members/1"):
			body = `{"user":{"id":"1"},"roles":["50"]}`
		case strings.HasSuffix(r.URL.Path, "/guilds/10"):
			body = `{"id":"10","owner_id":"99","roles":[{"id":"10","permissions":"1024"},{"id":"50","permissions":"0"}]}`
		case strings.HasSuffix(r.URL.Path, "/guilds/10/channels"):
			body = `[
				{"id":"20","guild_id":"10","type":0,"name":"weeknight","permission_overwrites":[{"id":"10","type":0,"deny":"1024"},{"id":"50","type":0,"allow":"1024"}]},
				{"id":"21","guild_id":"10","type":0,"name":"restricted","permission_overwrites":[{"id":"10","type":0,"deny":"1024"},{"id":"50","type":0,"allow":"1024"},{"id":"1","type":1,"deny":"1024"}]},
				{"id":"22","guild_id":"10","type":0,"name":"public"},
				{"id":"23","guild_id":"10","type":0,"name":"other","permission_overwrites":[{"id":"10","type":0,"deny":"1024"},{"id":"50","type":0,"allow":"1024"}]}
			]`
		default:
			t.Fatalf("unexpected permissions request %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	bot := trackerBot{guild: "10", channels: map[string]bool{"20": true, "21": true, "22": true}}
	channels, err := testDiscord(&bot, session).availableChannels(context.Background(), "1")
	if err != nil || len(channels) != 1 || channels[0].ID != "20" {
		t.Fatalf("available channels = %v, %v", channels, err)
	}
}

func testDiscord(bot *trackerBot, session *discordgo.Session) directDiscord {
	return directDiscord{session: session, cfg: options{guild: bot.guild, channels: bot.channels}}
}

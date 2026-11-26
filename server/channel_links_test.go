package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDeviceChannelScopes(t *testing.T) {
	ctx := context.Background()
	data, err := openStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer data.db.Close()
	if err := data.registerChannels("10", map[string]bool{"20": true, "21": true}); err != nil {
		t.Fatal(err)
	}
	canViewSecond := true
	var discordError error
	api := deviceAPI{
		store: data, refresh: func() {},
		channelsForUser: func(context.Context, string) ([]trackingChannel, error) {
			if discordError != nil {
				return nil, discordError
			}
			result := []trackingChannel{{ID: "20", Name: "Weeknight"}}
			if canViewSecond {
				result = append(result, trackingChannel{ID: "21", Name: "Weekend"})
			}
			return result, nil
		},
	}.handler()
	issue := func(channel, owner string) string {
		t.Helper()
		code, err := data.issueCode(ctx, channel, owner, "Discord Display Name", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	redeem := func(code, token string, status int) (string, string) {
		t.Helper()
		result := deviceRequest(t, api, "POST", "/channel-links", token, `{"code":"`+code+`"}`, status)
		if status != 200 {
			return "", ""
		}
		var reply struct {
			Token   string `json:"device_token"`
			Channel string `json:"channel_id"`
			Name    string `json:"discord_username"`
		}
		if err := json.Unmarshal(result.Body.Bytes(), &reply); err != nil || reply.Token == "" || reply.Name != "Discord Display Name" {
			t.Fatalf("channel link result was invalid: %+v, %v", reply, err)
		}
		return reply.Token, reply.Channel
	}
	list := func(token string, want ...string) {
		t.Helper()
		response := deviceRequest(t, api, "GET", "/channels", token, "", 200)
		var channels []trackingChannel
		if err := json.Unmarshal(response.Body.Bytes(), &channels); err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(channels))
		for _, channel := range channels {
			got = append(got, channel.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("device boards = %v, want %v", got, want)
		}
	}

	firstCode, secondCode := issue("20", "1"), issue("21", "1")
	pc, board := redeem(firstCode, "", 200)
	if board != "20" {
		t.Fatalf("first code linked board %q", board)
	}
	list(pc, "20")
	redeem(firstCode, "", 404)
	canViewSecond = false
	redeem(secondCode, pc, 403)
	canViewSecond = true
	if token, board := redeem(secondCode, pc, 200); token != pc || board != "21" {
		t.Fatal("adding a board did not preserve the device credential")
	}
	list(pc, "20", "21")
	otherPC, _ := redeem(issue("20", "1"), "", 200)
	list(otherPC, "20")
	otherCode := issue("21", "2")
	redeem(otherCode, pc, 403)
	otherAccount, _ := redeem(otherCode, "", 200)
	if owner, err := data.credentialOwner(ctx, otherAccount, time.Now()); err != nil || owner != "2" {
		t.Fatalf("other account code was not reusable by its issuer: %q, %v", owner, err)
	}

	deviceRequest(t, api, "PUT", "/characters", pc, `[{"game_key":"mage","display_name":"Mage"},{"game_key":"rogue","display_name":"Rogue"}]`, 204)
	characters, err := data.characters(ctx, "1")
	if err != nil || len(characters) != 2 {
		t.Fatalf("test catalog = %v, %v", characters, err)
	}
	mage, rogue := characters[0].ID, characters[1].ID
	move := func(token, id, payload string, status int) {
		t.Helper()
		deviceRequest(t, api, "PUT", "/characters/"+id+"/channel", token, payload, status)
	}
	move(otherPC, mage, `{"channel_id":"21"}`, 403)
	move(pc, mage, `{"channel_id":"21"}`, 204)
	move(pc, rogue, `{"channel_id":"21"}`, 204)
	move(otherPC, mage, `{"channel_id":"20"}`, 409)
	move(otherPC, mage, `{"channel_id":null}`, 409)
	move(pc, mage, `{}`, 400)
	move(otherAccount, mage, `{"channel_id":"21"}`, 403)
	deviceRequest(t, api, "PUT", "/channels/20/selection", pc, `{"character_ids":["`+mage+`"]}`, 409)
	result := deviceRequest(t, api, "GET", "/characters", otherPC, "", 200)
	if strings.Contains(result.Body.String(), `"channel_id"`) || strings.Contains(result.Body.String(), `"tracking":true`) {
		t.Fatal("another device saw unlinked character assignments")
	}
	deviceRequest(t, api, "PUT", "/characters", otherPC, `[{"game_key":"mage","display_name":"Unscoped rename"}]`, 204)
	rows, err := data.roster(ctx, "21")
	if err != nil || len(rows) != 2 || rows[0].Name != "Mage" || !rows[0].Primary {
		t.Fatalf("two characters share board 21: %v, %v", rows, err)
	}
	snapshot := `{"saved_at":100,"level":18,"xp":400,"max_xp":1000}`
	deviceRequest(t, api, "PUT", "/characters/"+mage+"/snapshot", otherPC, snapshot, 403)
	deviceRequest(t, api, "PUT", "/characters/"+mage+"/snapshot", pc, snapshot, 204)
	backupPC, _ := redeem(issue("21", "1"), "", 200)
	device, err := data.credential(ctx, pc, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	canViewSecond = false
	list(pc, "20")
	links := deviceRequest(t, api, "GET", "/channel-links", pc, "", 200).Body.String()
	if !strings.Contains(links, `{"channel_id":"20","name":"Weeknight","available":true}`) ||
		!strings.Contains(links, `{"channel_id":"21","name":"Unavailable board","available":false}`) ||
		strings.Contains(links, "Weekend") {
		t.Fatalf("unavailable link exposed Discord board data: %s", links)
	}
	move(pc, mage, `{"channel_id":"20"}`, 409)
	deviceRequest(t, api, "PUT", "/characters/"+mage+"/snapshot", pc, snapshot, 403)
	discordError = errBrokerThrottled
	deviceRequest(t, api, "GET", "/channel-links", pc, "", 503)
	discordError = errors.New("Discord unavailable")
	links = deviceRequest(t, api, "GET", "/channel-links", pc, "", 200).Body.String()
	if strings.Count(links, "Unavailable board") != 2 {
		t.Fatalf("device cannot obtain links to remove during a Discord outage: %s", links)
	}
	deviceRequest(t, api, "DELETE", "/channel-links/21", "", "", 404)
	deviceRequest(t, api, "DELETE", "/channel-links/invalid", pc, "", 400)
	deviceRequest(t, api, "DELETE", "/channel-links/21", pc, "", 204)
	deviceRequest(t, api, "DELETE", "/channel-links/21", pc, "", 204)
	stale := channelAccess{device: device, channels: map[string]bool{"20": true, "21": true}}
	changed, err := data.saveXP(ctx, "1", mage, xpSnapshot{SavedAt: 101, Level: 19, XP: 0, MaxXP: 1000}, time.Now(), &stale)
	if changed || !errors.Is(err, errUntracked) {
		t.Fatalf("a request checked before unlink updated the board: %v, %v", changed, err)
	}
	discordError = nil
	canViewSecond = true
	list(pc, "20")
	links = deviceRequest(t, api, "GET", "/channel-links", pc, "", 200).Body.String()
	if strings.Contains(links, `"channel_id":"21"`) {
		t.Fatalf("device still lists the removed board: %s", links)
	}
	list(backupPC, "21")
	result = deviceRequest(t, api, "GET", "/characters", pc, "", 200)
	if strings.Contains(result.Body.String(), `"channel_id"`) || strings.Contains(result.Body.String(), `"tracking":true`) {
		t.Fatal("device saw assignments on its removed board")
	}
	move(pc, mage, `{"channel_id":"21"}`, 403)
	deviceRequest(t, api, "PUT", "/channels/21/selection", pc, `{"character_ids":[]}`, 403)
	deviceRequest(t, api, "PUT", "/characters/"+mage+"/snapshot", pc, snapshot, 403)
	deviceRequest(t, api, "DELETE", "/channel-links/20", pc, "", 204)
	list(pc)
	list(otherPC, "20")
	if token, channel := redeem(issue("21", "1"), pc, 200); token != pc || channel != "21" {
		t.Fatal("relink should preserve the device after its last board is removed")
	}
	redeem(issue("20", "1"), pc, 200)
	move(pc, mage, `{"channel_id":"20"}`, 204)
	rows, err = data.roster(ctx, "21")
	if err != nil || len(rows) != 1 || rows[0].Name != "Rogue" || !rows[0].Primary {
		t.Fatalf("board 21 after moving its primary: %v, %v", rows, err)
	}
	rows, err = data.roster(ctx, "20")
	if err != nil || len(rows) != 1 || rows[0].Name != "Mage" || rows[0].XP != 400 {
		t.Fatalf("board 20 after the explicit move: %v, %v", rows, err)
	}
	move(pc, mage, `{"channel_id":null}`, 204)
	deviceRequest(t, api, "PUT", "/characters/"+mage+"/snapshot", pc, snapshot, 403)
	if err := data.revokePCs(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	deviceRequest(t, api, "GET", "/channels", pc, "", 404)
	deviceRequest(t, api, "GET", "/channels", otherPC, "", 404)
	list(otherAccount, "21")
}

func TestChannelScopeMigrationUsesExplicitSelections(t *testing.T) {
	ctx := context.Background()
	db, err := openStoreDB(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(schema + `
		INSERT INTO tracked_channels VALUES ('20','10'),('21','10'),('22','10');
		INSERT INTO characters VALUES ('1','a','mage','Mage'),('1','b','rogue','Rogue');
		INSERT INTO channel_character_links VALUES ('20','1','a',0),('21','1','a',1),('20','1','b',1);
		INSERT INTO latest_character_snapshots VALUES ('1','a',100,110,18,400,1000);
		INSERT INTO pairing_codes VALUES ('1','Old code',x'0102',9999999999);
	`); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("A", 43)
	hash := sha256.Sum256([]byte(token))
	if _, err := db.Exec(`INSERT INTO linked_devices VALUES (?, '1')`, hash[:]); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := initializeStore(db, now); err != nil {
		t.Fatal(err)
	}
	data := &store{db}
	device, err := data.credential(ctx, token, now)
	if err != nil || device.owner != "1" {
		t.Fatalf("migrated credential owner = %q, %v", device.owner, err)
	}
	channels, err := deviceChannels(ctx, db, device)
	if err != nil || len(channels) != 2 || !channels["20"] || !channels["21"] {
		t.Fatalf("migrated channels = %v, %v", channels, err)
	}
	rows, err := data.roster(ctx, "21")
	if err != nil || len(rows) != 1 || rows[0].CharacterID != "a" || rows[0].XP != 400 || !rows[0].Primary {
		t.Fatalf("migrated primary and XP = %v, %v", rows, err)
	}
	rows, err = data.roster(ctx, "20")
	if err != nil || len(rows) != 1 || rows[0].CharacterID != "b" {
		t.Fatalf("migrated other explicit selection = %v, %v", rows, err)
	}
	if err := data.selectCharacters(ctx, "20", "1", []string{"a"}, "a"); !errors.Is(err, errConflict) {
		t.Fatalf("duplicate selection after migration = %v", err)
	}
	var codes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pairing_codes`).Scan(&codes); err != nil || codes != 0 {
		t.Fatalf("unscoped codes after migration = %d, %v", codes, err)
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func brokerForTest(t *testing.T, discord discordTransport) *brokerService {
	t.Helper()
	session, err := discordgo.New("Bot test-bot-credential")
	if err != nil {
		t.Fatal(err)
	}
	session.Client = &http.Client{Transport: discord}
	cfg := options{guild: "10", channels: map[string]bool{"20": true}, players: map[string]bool{"30": true}, brokerKey: "test-key"}
	return newBrokerService(directDiscord{session: session, cfg: cfg}, "40")
}

func testDiscordResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func sendBrokerTest(b *brokerService, key, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	result := httptest.NewRecorder()
	b.handler().ServeHTTP(result, req)
	return result
}

const privateTestRoom = `{"id":"20","guild_id":"10","type":0,"permission_overwrites":[{"id":"10","type":0,"allow":"0","deny":"1024"}]}`

func TestBrokerScopeAndMentionControls(t *testing.T) {
	var calls, edits int
	b := brokerForTest(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20"):
			return testDiscordResponse(200, privateTestRoom), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20/messages/51"):
			return testDiscordResponse(200, `{"id":"51","channel_id":"20","author":{"id":"41"},"content":"## Forever XP\nTest"}`), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20/messages/50"):
			return testDiscordResponse(200, `{"id":"50","channel_id":"20","author":{"id":"40"},"content":"## Forever XP\nTest","components":[{"type":1,"components":[{"type":2,"style":2,"label":"Link PC","custom_id":"xp:pair"},{"type":2,"style":2,"label":"Refresh levels","custom_id":"xp:gap"}]}]}`), nil
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/channels/20/messages/50"):
			edits++
			var body struct {
				Mentions *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Mentions == nil ||
				len(body.Mentions.Parse)+len(body.Mentions.Users)+len(body.Mentions.Roles) != 0 {
				t.Fatalf("broker allowed mentions in update: %+v, %v", body, err)
			}
			return testDiscordResponse(200, `{"id":"50","channel_id":"20"}`), nil
		default:
			t.Fatalf("unexpected Discord operation %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})
	rpc := func(key, body string) int {
		return sendBrokerTest(b, key, http.MethodPost, "/v1/discord", body).Code
	}
	for _, fixture := range []struct {
		key, body string
		want      int
	}{
		{"wrong-key", `{"operation":"private","channel":"20"}`, 401},
		{"test-key", `{"operation":"private","channel":"21"}`, 403},
		{"test-key", `{"operation":"channels","user":"31"}`, 403},
		{"test-key", `{"operation":"GET https://discord.com/api/v10"}`, 403},
		{"test-key", `{"operation":"edit","channel":"20","board":"50","text":"arbitrary content"}`, 403},
		{"test-key", `{"operation":"edit","channel":"20","board":"50","text":"## Forever XP\nTest","image":"AAAA"}`, 403},
		{"test-key", `{"operation":"private","channel":"20","extra":"unsupported"}`, 400},
	} {
		if code := rpc(fixture.key, fixture.body); code != fixture.want {
			t.Fatalf("request %s got %d, expected %d", fixture.body, code, fixture.want)
		}
	}
	if calls != 0 {
		t.Fatalf("%d Discord calls for unauthorized, invalid or out-of-scope operations", calls)
	}
	if code := rpc("test-key", `{"operation":"edit","channel":"20","board":"51","text":"## Forever XP\nTest"}`); code != 403 || edits != 0 {
		t.Fatalf("edited another author's board: code=%d, edits=%d", code, edits)
	}
	if code := rpc("test-key", `{"operation":"edit","channel":"20","board":"50","text":"## Forever XP\n@everyone"}`); code != 200 || edits != 1 {
		t.Fatalf("owned board update failed: code=%d, edits=%d", code, edits)
	}
	if code := rpc("test-key", `{"operation":"rollback","channel":"20","board":"50"}`); code != 403 {
		t.Fatalf("rollback accepted a board that the broker did not just create: %d", code)
	}
	if code := rpc("test-key", `{"operation":"create","channel":"20","interaction":"300","text":"## Forever XP\nTest"}`); code != 403 {
		t.Fatalf("board creation accepted a forged interaction: %d", code)
	}
}

func TestBrokerInteractionRedactionAndOneUse(t *testing.T) {
	var replies int
	b := brokerForTest(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20"):
			return testDiscordResponse(200, privateTestRoom), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/interactions/70/discord-only-fixture-token/callback"):
			replies++
			var response struct {
				Data struct{ Flags int }
			}
			if err := json.NewDecoder(r.Body).Decode(&response); err != nil || response.Data.Flags != int(discordgo.MessageFlagsEphemeral) {
				t.Fatalf("interaction response was not ephemeral: %+v, %v", response, err)
			}
			return testDiscordResponse(204, ""), nil
		default:
			t.Fatal("unexpected mock Discord operation")
			return nil, nil
		}
	})
	event := &discordgo.Interaction{
		ID: "70", AppID: "40", GuildID: "10", ChannelID: "20", Token: "discord-only-fixture-token",
		Type: discordgo.InteractionApplicationCommand, Data: discordgo.ApplicationCommandInteractionData{Name: linkCommand},
		Member: &discordgo.Member{User: &discordgo.User{ID: "30", Username: "player"}},
	}
	b.acceptEvent(context.Background(), gatewayInteraction{full: event, born: time.Now()})
	rpc := func(body string) *httptest.ResponseRecorder {
		return sendBrokerTest(b, "test-key", http.MethodPost, "/v1/discord", body)
	}
	const reply = `{"operation":"reply","interaction":"70","reply":{"text":"Use this code","pc_links":true}}`
	if code := rpc(reply).Code; code != 403 {
		t.Fatalf("reply accepted before event delivery: %d", code)
	}
	delivery := sendBrokerTest(b, "test-key", http.MethodGet, "/v1/events", "")
	if delivery.Code != 200 || strings.Contains(delivery.Body.String(), event.Token) {
		t.Fatal("event could not be delivered without exposing the Discord token")
	}
	var received brokerResponse
	if err := json.Unmarshal(delivery.Body.Bytes(), &received); err != nil || received.Event == nil ||
		received.Event.ID != event.ID || received.Event.ApplicationCommandData().Name != linkCommand ||
		received.Event.Member.User.ID != event.Member.User.ID || received.Event.Token != "" {
		t.Fatalf("app received incomplete or unsanitized tracker event: %v", err)
	}
	if code := rpc(`{"operation":"reply","interaction":"70","reply":{"text":"Disconnect PCs","confirm_disconnect":true}}`).Code; code != 403 {
		t.Fatalf("pairing accepted the disconnect confirmation control: %d", code)
	}
	if code := rpc(reply).Code; code != 200 {
		t.Fatalf("first ephemeral reply returned %d", code)
	}
	if code := rpc(reply).Code; code != 403 || replies != 1 {
		t.Fatalf("replayed interaction returned %d, sent %d replies", code, replies)
	}
	if code := rpc(`{"operation":"finish","interaction":"70","text":"Try to edit"}`).Code; code != 403 {
		t.Fatalf("reply edit accepted without a defer: %d", code)
	}
}

func TestBrokerRefreshesPrivateReplyWithoutRetainingItsOldChart(t *testing.T) {
	const boardID = "50"
	const interactionToken = "private-preview-fixture-token"
	var callbacks, patches int
	b := brokerForTest(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20"):
			return testDiscordResponse(200, privateTestRoom), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20/messages/"+boardID):
			return testDiscordResponse(200, `{"id":"50","channel_id":"20","author":{"id":"40"},"content":"## Forever XP\nTest","components":[{"type":1,"components":[{"type":2,"style":2,"label":"Link Channel","custom_id":"xp:pair"},{"type":2,"style":2,"label":"Refresh levels","custom_id":"xp:gap"}]}]}`), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/interactions/70/"+interactionToken+"/callback"):
			callbacks++
			var ack discordgo.InteractionResponse
			if err := json.NewDecoder(r.Body).Decode(&ack); err != nil ||
				ack.Type != discordgo.InteractionResponseDeferredMessageUpdate || ack.Data != nil {
				t.Fatalf("acknowledge update of the original private message: %+v, %v", ack, err)
			}
			return testDiscordResponse(204, ""), nil
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/webhooks/40/"+interactionToken+"/messages/@original"):
			patches++
			var edit struct {
				Content     string
				Attachments []*discordgo.MessageAttachment
				Components  []struct{ Components []discordgo.Button }
				Mentions    *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
			}
			graphic := readDiscordMessage(t, r, &edit)
			if edit.Content != "Updated XP" || edit.Mentions == nil ||
				len(edit.Mentions.Parse)+len(edit.Mentions.Users)+len(edit.Mentions.Roles) != 0 ||
				len(edit.Components) != 1 || len(edit.Components[0].Components) != 2 ||
				edit.Components[0].Components[0].URL != "https://discord.com/channels/10/20/50" ||
				edit.Components[0].Components[1].CustomID != refreshButtonID {
				t.Fatalf("unexpected private refresh edit: %+v", edit)
			}
			if patches == 1 {
				if graphic == nil || len(edit.Attachments) != 1 || edit.Attachments[0].ID != "0" {
					t.Fatal("private refresh did not replace the previous chart")
				}
				return testDiscordResponse(403, `{"code":50013,"message":"Missing Permissions"}`), nil
			}
			if graphic != nil || edit.Attachments == nil || len(edit.Attachments) != 0 {
				t.Fatal("text fallback did not clear the previous chart")
			}
			return testDiscordResponse(200, `{"id":"61","flags":64}`), nil
		default:
			t.Fatalf("unexpected Discord operation %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})
	event := &discordgo.Interaction{
		ID: "70", AppID: "40", GuildID: "10", ChannelID: "20", Token: interactionToken,
		Type: discordgo.InteractionMessageComponent, Data: discordgo.MessageComponentInteractionData{CustomID: refreshButtonID},
		Member:  &discordgo.Member{User: &discordgo.User{ID: "30"}},
		Message: &discordgo.Message{ID: "61", Author: &discordgo.User{ID: "41"}, Flags: discordgo.MessageFlagsEphemeral},
	}
	if b.sanitizeEvent(event) != nil {
		t.Fatal("broker accepted another author's preview button")
	}
	event.Message.Author.ID = b.botID
	b.acceptEvent(context.Background(), gatewayInteraction{full: event, born: time.Now()})
	delivery := sendBrokerTest(b, "test-key", http.MethodGet, "/v1/events", "")
	var received brokerResponse
	if err := json.Unmarshal(delivery.Body.Bytes(), &received); delivery.Code != 200 || err != nil || received.Event == nil ||
		received.Event.Message != nil || received.Event.Token != "" || received.Event.MessageComponentData().CustomID != refreshButtonID {
		t.Fatalf("preview metadata crossed the broker boundary: status=%d, error=%v", delivery.Code, err)
	}
	rpc := func(request brokerRequest) int {
		t.Helper()
		data, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return sendBrokerTest(b, "test-key", http.MethodPost, "/v1/discord", string(data)).Code
	}
	if code := rpc(brokerRequest{Operation: "reply", Interaction: event.ID, Reply: &trackerReply{Deferred: true}}); code != 200 {
		t.Fatalf("defer private preview update = %d", code)
	}
	graphic, err := prepareLevelChart(chartFixture()[:1]).graphic()
	if err != nil {
		t.Fatal(err)
	}
	finish := brokerRequest{Operation: "finish", Interaction: event.ID, Board: boardID, Text: "Updated XP", Image: graphic}
	if code := rpc(finish); code != 502 || patches != 1 {
		t.Fatalf("missing attachment permissions = %d, %d patches", code, patches)
	}
	finish.Image = nil
	if code := rpc(finish); code != 200 || callbacks != 1 || patches != 2 {
		t.Fatalf("finish in place = %d, %d callbacks, %d patches", code, callbacks, patches)
	}
	if code := rpc(finish); code != 403 || patches != 2 {
		t.Fatalf("duplicate finish = %d, %d patches", code, patches)
	}
}

func TestBrokerRequestRateAndSanitizedErrors(t *testing.T) {
	b := brokerForTest(t, func(*http.Request) (*http.Response, error) {
		return testDiscordResponse(403, `{"code":50013,"message":"private upstream response fixture"}`), nil
	})
	rpc := func() *httptest.ResponseRecorder {
		return sendBrokerTest(b, "test-key", http.MethodPost, "/v1/discord", `{"operation":"private","channel":"20"}`)
	}
	result := rpc()
	if result.Code != 502 || result.Body.String() != "{\"error\":50013}\n" {
		t.Fatalf("broker returned an unexpected upstream error body: code=%d", result.Code)
	}
	b.rateMu.Lock()
	b.tokens = 0
	b.lastToken = time.Now()
	b.rateMu.Unlock()
	if code := rpc().Code; code != http.StatusTooManyRequests {
		t.Fatalf("exhausted broker limit returned %d", code)
	}
}

func TestBrokerPCLinkConfirmationScope(t *testing.T) {
	reply := &trackerReply{Text: "Disconnect all PCs?", ConfirmDisconnect: true}
	for _, test := range []struct {
		button  string
		allowed bool
	}{
		{pcLinksButton, true},
		{legacyRevokeButton, true},
		{disconnectPCsButton, false},
		{"xp:pair", false},
	} {
		interaction := &discordgo.Interaction{Data: discordgo.MessageComponentInteractionData{CustomID: test.button}}
		if allowed := validTrackerReply(interaction, reply); allowed != test.allowed {
			t.Errorf("confirmation on %s: allowed = %v, want %v", test.button, allowed, test.allowed)
		}
	}
}

func TestBrokerClientRecognizesThrottledAccessCheck(t *testing.T) {
	client := brokerClient{http: &http.Client{Transport: discordTransport(func(*http.Request) (*http.Response, error) {
		return testDiscordResponse(http.StatusTooManyRequests, "Broker request limit"), nil
	})}}
	if _, err := client.availableChannels(context.Background(), "30"); !errors.Is(err, errBrokerThrottled) {
		t.Fatalf("a broker HTTP 429 reported %v, want a throttled lookup", err)
	}
}

func TestBrokerManagerCreatesOneBoardPerInteraction(t *testing.T) {
	var posts, edits int
	b := brokerForTest(t, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/channels/20"):
			return testDiscordResponse(200, privateTestRoom), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/interactions/75/manager-only-token/callback"):
			return testDiscordResponse(204, ""), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/channels/20/messages"):
			posts++
			return testDiscordResponse(200, `{"id":"50","channel_id":"20"}`), nil
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/webhooks/40/manager-only-token/messages/@original"):
			edits++
			return testDiscordResponse(200, `{"id":"51","channel_id":"20"}`), nil
		default:
			t.Fatal("unexpected mock Discord operation")
			return nil, nil
		}
	})
	event := &discordgo.Interaction{
		ID: "75", AppID: "40", GuildID: "10", ChannelID: "20", Token: "manager-only-token",
		Type: discordgo.InteractionApplicationCommand, Data: discordgo.ApplicationCommandInteractionData{Name: boardCommand},
		Member: &discordgo.Member{
			Permissions: discordgo.PermissionManageChannels,
			User:        &discordgo.User{ID: "30", Username: "manager"},
		},
	}
	b.acceptEvent(context.Background(), gatewayInteraction{full: event, born: time.Now()})
	delivery := sendBrokerTest(b, "test-key", http.MethodGet, "/v1/events", "")
	if delivery.Code != 200 {
		t.Fatalf("manager action failed delivery: %d", delivery.Code)
	}
	rpc := func(body string) *httptest.ResponseRecorder {
		return sendBrokerTest(b, "test-key", http.MethodPost, "/v1/discord", body)
	}
	if result := rpc(`{"operation":"reply","interaction":"75","reply":{"deferred":true}}`); result.Code != 200 {
		t.Fatalf("manager action could not defer a reply: %d", result.Code)
	}
	const create = `{"operation":"create","channel":"20","interaction":"75","text":"## Forever XP\nRoster"}`
	for range 2 {
		if result := rpc(create); result.Code != 200 || result.Body.String() != "{\"board_id\":\"50\"}\n" {
			t.Fatalf("creation or replay failed: %d, %q", result.Code, result.Body.String())
		}
	}
	if posts != 1 {
		t.Fatalf("replayed manager interaction created %d boards", posts)
	}
	const finish = `{"operation":"finish","interaction":"75","text":"Board is ready"}`
	if result := rpc(finish); result.Code != 200 {
		t.Fatalf("manager action could not finish its reply: %d", result.Code)
	}
	if result := rpc(finish); result.Code != 403 || edits != 1 {
		t.Fatalf("manager action replay was accepted: code=%d, edits=%d", result.Code, edits)
	}
}

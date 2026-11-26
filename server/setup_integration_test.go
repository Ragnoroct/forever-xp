package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

// TestNativeSetupIntegration runs the production app and broker handlers on
// disposable sockets. Only Discord's Gateway input and REST replies are fixtures.
func TestNativeSetupIntegration(t *testing.T) {
	executable := os.Getenv("FOREVER_XP_TEST_SETUP")
	if executable == "" || runtime.GOOS != "windows" {
		t.Skip("set FOREVER_XP_TEST_SETUP to a native Windows Setup executable")
	}
	executable, err := filepath.Abs(executable)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(executable); err != nil {
		t.Fatal(err)
	}
	// Keep the socket path short for Windows AF_UNIX and separate from the real pilot.
	directory, err := os.MkdirTemp("", "fxp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Error(err)
		}
	})
	socket, err := net.Listen("unix", filepath.Join(directory, "broker.sock"))
	if err != nil {
		t.Fatalf("listen on the fixture broker socket: %v", err)
	}
	defer socket.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	cfg := options{
		mode: "app", address: address, database: filepath.Join(directory, "fixture.db"),
		brokerSocket: socket.Addr().String(), brokerKey: "setup-integration-fixture",
		guild: "10", channels: map[string]bool{"20": true, "21": true},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	discord := &setupDiscordFixture{boards: make(map[string]setupDiscordMessage), exchanges: make(map[string]setupDiscordExchange)}
	session, err := discordgo.New("Bot fixture")
	if err != nil {
		t.Fatal(err)
	}
	session.Client = &http.Client{Transport: discordTransport(discord.roundTrip)}
	broker := newBrokerService(directDiscord{session: session, cfg: cfg}, "40")
	brokerServer := &http.Server{Handler: broker.handler()}
	defer brokerServer.Close()
	go brokerServer.Serve(socket)
	go broker.readEvents(ctx)

	api := &setupTestAPI{ctx: ctx, cfg: cfg}
	if err := api.start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := api.stop(); err != nil {
			t.Error(err)
		}
	}()
	var eventNumber int
	var control sync.Mutex
	routes := http.NewServeMux()
	routes.HandleFunc("GET /broker/ready", func(w http.ResponseWriter, r *http.Request) {
		// Leave headroom for board edits and Setup's background sync in the accelerated fixture.
		broker.rateMu.Lock()
		credits := broker.tokens + 4*time.Since(broker.lastToken).Seconds()
		broker.rateMu.Unlock()
		writeSetupFixtureJSON(w, credits >= 12)
	})
	routes.HandleFunc("POST /interactions/{channel}/{action}", func(w http.ResponseWriter, r *http.Request) {
		channel, action := r.PathValue("channel"), r.PathValue("action")
		control.Lock()
		defer control.Unlock()
		eventNumber++
		id := strconv.Itoa(100 + eventNumber)
		event := setupInteraction(channel, action, id)
		if event == nil || !cfg.channels[channel] {
			http.NotFound(w, r)
			return
		}
		select {
		case broker.incoming <- gatewayInteraction{full: event, born: time.Now()}:
			writeSetupFixtureJSON(w, id)
		default:
			http.Error(w, "fixture event queue full", http.StatusServiceUnavailable)
		}
	})
	routes.HandleFunc("GET /interactions/{id}", func(w http.ResponseWriter, r *http.Request) {
		discord.mu.Lock()
		defer discord.mu.Unlock()
		writeSetupFixtureJSON(w, discord.exchanges[r.PathValue("id")])
	})
	routes.HandleFunc("GET /boards/{channel}", func(w http.ResponseWriter, r *http.Request) {
		discord.mu.Lock()
		defer discord.mu.Unlock()
		writeSetupFixtureJSON(w, discord.boards[r.PathValue("channel")])
	})
	for operation, run := range map[string]func() error{"stop": api.stop, "start": api.start} {
		routes.HandleFunc("POST /api/"+operation, func(w http.ResponseWriter, r *http.Request) {
			control.Lock()
			defer control.Unlock()
			if err := run(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeSetupFixtureJSON(w, true)
		})
	}
	bridge := httptest.NewServer(routes)
	defer bridge.Close()
	cmd := exec.CommandContext(ctx, "python", "-B", filepath.Join("..", "tests", "setup-qa.py"),
		"--integration", bridge.URL, "http://"+address, cfg.database, executable)
	output, err := cmd.CombinedOutput()
	t.Logf("%s", output)
	if err != nil {
		t.Fatal(err)
	}
}

type setupTestAPI struct {
	ctx    context.Context
	cfg    options
	cancel context.CancelFunc
	done   chan error
}

func (api *setupTestAPI) start() error {
	if api.cancel != nil {
		return errors.New("fixture API is already running")
	}
	ctx, cancel := context.WithCancel(api.ctx)
	done := make(chan error, 1)
	api.cancel, api.done = cancel, done
	go func() { done <- runServer(ctx, api.cfg) }()
	client := &http.Client{Timeout: 200 * time.Millisecond}
	defer client.CloseIdleConnections()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	check := time.NewTicker(50 * time.Millisecond)
	defer check.Stop()
	for {
		select {
		case err := <-done:
			api.cancel = nil
			cancel()
			return fmt.Errorf("fixture API stopped before becoming ready: %v", err)
		case <-deadline.C:
			_ = api.stop()
			return errors.New("fixture API did not become ready")
		case <-check.C:
			response, err := client.Get("http://" + api.cfg.address + "/api/v1/status")
			if err == nil {
				response.Body.Close()
				if response.StatusCode == http.StatusNotFound && response.ContentLength == 0 &&
					response.Header.Get("Cache-Control") == "no-store" {
					return nil
				}
			}
		}
	}
}

func (api *setupTestAPI) stop() error {
	if api.cancel == nil {
		return nil
	}
	api.cancel()
	api.cancel = nil
	return <-api.done
}

func setupInteraction(channel, action, id string) *discordgo.Interaction {
	event := &discordgo.Interaction{
		ID: id, AppID: "40", Token: "fixture-" + id, GuildID: "10", ChannelID: channel,
		Member: &discordgo.Member{Nick: "Test Player", User: &discordgo.User{ID: "30", Username: "fixture-player"}},
	}
	switch action {
	case boardCommand, "denied-board", linkCommand, refreshCommand:
		event.Type = discordgo.InteractionApplicationCommand
		command := action
		if action == "denied-board" {
			command = boardCommand
		} else if action == boardCommand {
			event.Member.Permissions = discordgo.PermissionManageChannels
		}
		event.Data = discordgo.ApplicationCommandInteractionData{Name: command}
	case "pair", "gap", "pc-links", "revoke-confirm":
		event.Type = discordgo.InteractionMessageComponent
		event.Message = &discordgo.Message{ID: "5" + channel, ChannelID: channel, Author: &discordgo.User{ID: "40"}}
		if action == "pc-links" || action == "revoke-confirm" {
			event.Message.ID = "6" + id
			event.Message.Flags = discordgo.MessageFlagsEphemeral
		}
		event.Data = discordgo.MessageComponentInteractionData{CustomID: "xp:" + action}
	default:
		return nil
	}
	return event
}

func writeSetupFixtureJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

type setupDiscordFixture struct {
	mu        sync.Mutex
	boards    map[string]setupDiscordMessage
	exchanges map[string]setupDiscordExchange
}

type setupDiscordMessage struct {
	ID          string                            `json:"id"`
	Channel     string                            `json:"channel_id"`
	Author      *discordgo.User                   `json:"author"`
	Content     string                            `json:"content"`
	Components  json.RawMessage                   `json:"components"`
	Attachments []discordgo.MessageAttachment     `json:"attachments"`
	Mentions    *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
	Chart       string                            `json:"chart"`
}

type setupDiscordExchange struct {
	Reply *struct {
		Type discordgo.InteractionResponseType `json:"type"`
		Data struct {
			Flags discordgo.MessageFlags `json:"flags"`
			setupDiscordMessage
		} `json:"data"`
	} `json:"reply"`
	Edit *setupDiscordMessage `json:"edit"`
}

const setupFirstRoom = `{"id":"20","name":"forever-party","guild_id":"10","type":0,"permission_overwrites":[{"id":"10","type":0,"allow":"0","deny":"1024"},{"id":"30","type":1,"allow":"1024","deny":"0"}]}`
const setupSecondRoom = `{"id":"21","name":"weekend-party","guild_id":"10","type":0,"permission_overwrites":[{"id":"10","type":0,"allow":"0","deny":"1024"},{"id":"30","type":1,"allow":"1024","deny":"0"}]}`

func (d *setupDiscordFixture) roundTrip(r *http.Request) (*http.Response, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion)
	switch r.Method + " " + path {
	case "GET /guilds/10/members/30":
		return testDiscordResponse(200, `{"user":{"id":"30","username":"fixture-player"},"roles":[]}`), nil
	case "GET /guilds/10":
		return testDiscordResponse(200, `{"id":"10","owner_id":"99","roles":[{"id":"10","permissions":"1024"}]}`), nil
	case "GET /guilds/10/channels":
		return testDiscordResponse(200, "["+setupFirstRoom+","+setupSecondRoom+"]"), nil
	case "GET /channels/20":
		return testDiscordResponse(200, setupFirstRoom), nil
	case "GET /channels/21":
		return testDiscordResponse(200, setupSecondRoom), nil
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case len(parts) == 4 && parts[0] == "interactions" && parts[2] == "fixture-"+parts[1] && parts[3] == "callback" && r.Method == http.MethodPost:
		exchange := d.exchanges[parts[1]]
		if err := json.NewDecoder(r.Body).Decode(&exchange.Reply); err != nil {
			return nil, err
		}
		d.exchanges[parts[1]] = exchange
		return testDiscordResponse(204, ""), nil
	case len(parts) == 5 && parts[0] == "webhooks" && parts[1] == "40" && strings.HasPrefix(parts[2], "fixture-") && parts[3] == "messages" && parts[4] == "@original" && r.Method == http.MethodPatch:
		message, err := readSetupDiscordMessage(r)
		if err != nil {
			return nil, err
		}
		id := strings.TrimPrefix(parts[2], "fixture-")
		exchange := d.exchanges[id]
		exchange.Edit = &message
		d.exchanges[id] = exchange
		return setupDiscordResponse(message)
	case len(parts) >= 3 && parts[0] == "channels" && parts[2] == "messages":
		return d.boardRequest(r, parts[1], parts[3:])
	default:
		return nil, fmt.Errorf("unexpected fixture Discord route %s %s", r.Method, path)
	}
}

func (d *setupDiscordFixture) boardRequest(r *http.Request, channel string, messageID []string) (*http.Response, error) {
	current := d.boards[channel]
	if r.Method == http.MethodGet || r.Method == http.MethodPatch {
		if len(messageID) != 1 || current.ID == "" || current.ID != messageID[0] {
			return testDiscordResponse(404, `{"code":10008,"message":"Unknown Message"}`), nil
		}
		if r.Method == http.MethodGet {
			return setupDiscordResponse(current)
		}
	} else if r.Method != http.MethodPost || len(messageID) != 0 || current.ID != "" {
		return nil, fmt.Errorf("unexpected fixture board %s in %s", r.Method, channel)
	}
	message, err := readSetupDiscordMessage(r)
	if err != nil {
		return nil, err
	}
	message.ID, message.Channel, message.Author = "5"+channel, channel, &discordgo.User{ID: "40"}
	if message.Chart != "" {
		message.Attachments = []discordgo.MessageAttachment{{ID: "1", Filename: progressImageName}}
	}
	d.boards[channel] = message
	return setupDiscordResponse(message)
}

func setupDiscordResponse(message setupDiscordMessage) (*http.Response, error) {
	encoded, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	return testDiscordResponse(200, string(encoded)), nil
}

func readSetupDiscordMessage(r *http.Request) (setupDiscordMessage, error) {
	var message setupDiscordMessage
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		err := json.NewDecoder(r.Body).Decode(&message)
		return message, err
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return message, err
	}
	var payload []byte
	var chart []byte
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return message, err
		}
		data, err := io.ReadAll(io.LimitReader(part, brokerImageLimit+1))
		if err != nil {
			return message, err
		}
		switch {
		case part.FormName() == "payload_json":
			payload = data
		case part.FileName() == progressImageName:
			chart = data
		default:
			return message, fmt.Errorf("unexpected Discord multipart field %q", part.FormName())
		}
	}
	if err := json.Unmarshal(payload, &message); err != nil {
		return message, err
	}
	if _, err := png.Decode(bytes.NewReader(chart)); err != nil {
		return message, err
	}
	message.Chart = fmt.Sprintf("%x", sha256.Sum256(chart))
	return message, nil
}

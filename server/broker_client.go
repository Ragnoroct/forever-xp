package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

const brokerURL = "http://broker"

const (
	brokerImageLimit = 512 << 10
	brokerBodyLimit  = 768 << 10
	brokerReplyLimit = 32 << 10
)

type brokerRequest struct {
	Operation   string        `json:"operation"`
	User        string        `json:"user,omitempty"`
	Channel     string        `json:"channel,omitempty"`
	Board       string        `json:"board,omitempty"`
	Interaction string        `json:"interaction,omitempty"`
	Text        string        `json:"text,omitempty"`
	Image       []byte        `json:"image,omitempty"`
	Reply       *trackerReply `json:"reply,omitempty"`
	Nonce       string        `json:"nonce,omitempty"`
}

type brokerResponse struct {
	BoardID  string                 `json:"board_id,omitempty"`
	Attached bool                   `json:"attached,omitempty"`
	Channels []trackingChannel      `json:"channels,omitempty"`
	Event    *discordgo.Interaction `json:"event,omitempty"`
	Error    int                    `json:"error,omitempty"`
}

type brokerDiscordError int

func (brokerDiscordError) Error() string { return "Discord rejected the broker operation" }

var errBrokerUnavailable = errors.New("the Discord broker is unavailable")
var errBrokerThrottled = errors.New("the Discord broker is busy")

type brokerClient struct {
	http *http.Client
	key  string
}

func newBrokerClient(cfg options) brokerClient {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", cfg.brokerSocket)
		},
		IdleConnTimeout: 20 * time.Second,
		MaxConnsPerHost: 12,
	}
	client := &http.Client{
		Transport: transport, Timeout: 18 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return brokerClient{http: client, key: cfg.brokerKey}
}

func (b brokerClient) call(ctx context.Context, method, path string, payload []byte) (brokerResponse, error) {
	req, err := http.NewRequestWithContext(ctx, method, brokerURL+path, bytes.NewReader(payload))
	if err != nil {
		return brokerResponse{}, errBrokerUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+b.key)
	response, err := b.http.Do(req)
	if err != nil {
		return brokerResponse{}, errBrokerUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNoContent {
		return brokerResponse{}, nil
	}
	if response.StatusCode == http.StatusTooManyRequests {
		return brokerResponse{}, errBrokerThrottled
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusBadGateway {
		return brokerResponse{}, errBrokerUnavailable
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, brokerReplyLimit))
	var result brokerResponse
	if err := decoder.Decode(&result); err != nil {
		return brokerResponse{}, errBrokerUnavailable
	}
	switch {
	case result.Error == brokerPublicChannel:
		return brokerResponse{}, errPublicChannel
	case result.Error != 0:
		return brokerResponse{}, brokerDiscordError(result.Error)
	case response.StatusCode == http.StatusBadGateway:
		return brokerResponse{}, errBrokerUnavailable
	default:
		return result, nil
	}
}

func (b brokerClient) request(ctx context.Context, input brokerRequest) (brokerResponse, error) {
	payload, err := json.Marshal(input)
	if err != nil || len(payload) > brokerBodyLimit {
		return brokerResponse{}, errBrokerUnavailable
	}
	return b.call(ctx, http.MethodPost, "/v1/discord", payload)
}

func (b brokerClient) availableChannels(ctx context.Context, user string) ([]trackingChannel, error) {
	result, err := b.request(ctx, brokerRequest{Operation: "channels", User: user})
	if err == nil && result.Channels == nil {
		result.Channels = []trackingChannel{}
	}
	return result.Channels, err
}

func (b brokerClient) privateChannel(ctx context.Context, channel string) error {
	_, err := b.request(ctx, brokerRequest{Operation: "private", Channel: channel})
	return err
}

func (b brokerClient) reply(ctx context.Context, event *discordgo.Interaction, reply trackerReply) error {
	_, err := b.request(ctx, brokerRequest{Operation: "reply", Interaction: event.ID, Reply: &reply})
	return err
}

func (b brokerClient) finishReply(ctx context.Context, event *discordgo.Interaction, text, board string, image []byte) error {
	_, err := b.request(ctx, brokerRequest{Operation: "finish", Interaction: event.ID, Text: text, Board: board, Image: image})
	return err
}

func (b brokerClient) editBoard(ctx context.Context, channel, board, text string, image []byte) (bool, error) {
	result, err := b.request(ctx, brokerRequest{Operation: "edit", Channel: channel, Board: board, Text: text, Image: image})
	return result.Attached, err
}

func (b brokerClient) createBoard(ctx context.Context, channel, interaction, text string, image []byte) (string, error) {
	result, err := b.request(ctx, brokerRequest{Operation: "create", Channel: channel, Interaction: interaction, Text: text, Image: image})
	return result.BoardID, err
}

func (b brokerClient) removeBoard(ctx context.Context, channel, board string) error {
	_, err := b.request(ctx, brokerRequest{Operation: "rollback", Channel: channel, Board: board})
	return err
}

func (b brokerClient) announce(ctx context.Context, channel, board, levels, nonce string) error {
	_, err := b.request(ctx, brokerRequest{Operation: "milestone", Channel: channel, Board: board, Text: levels, Nonce: nonce})
	return err
}

func (b brokerClient) runEvents(ctx context.Context, bot *trackerBot) {
	workers := make(chan struct{}, 8)
	var running sync.WaitGroup
	defer running.Wait()
	available := true
	for ctx.Err() == nil {
		got, err := b.call(ctx, http.MethodGet, "/v1/events", nil)
		if err != nil {
			if available && ctx.Err() == nil {
				log.Print("Discord broker unavailable; waiting to reconnect.")
			}
			available = false
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
			}
			continue
		}
		if !available {
			log.Print("Discord broker connected.")
			bot.queueRefresh()
			available = true
		}
		if got.Event != nil {
			select {
			case workers <- struct{}{}:
				running.Add(1)
				go func() {
					defer running.Done()
					defer func() { <-workers }()
					bot.handle(ctx, b, got.Event)
				}()
			default:
				// Reject overload by letting Discord expire the undeliverable event.
			}
		}
	}
}

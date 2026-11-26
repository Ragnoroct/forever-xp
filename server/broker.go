package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/bwmarrin/discordgo"
)

const (
	brokerPublicChannel   = -1
	brokerAcknowledgeTime = 2800 * time.Millisecond
	brokerInteractionTTL  = 60 * time.Second
	brokerPollTime        = 12 * time.Second
)

var (
	errBrokerScope = errors.New("broker operation outside configured scope")
	milestoneSpan  = regexp.MustCompile("^[0-9]{1,10}\\.[0-9]–[0-9]{1,10}\\.[0-9]$")
)

type brokerService struct {
	directDiscord
	botID string
	key   string

	requests chan struct{}
	poller   chan struct{}
	incoming chan gatewayInteraction
	events   chan *brokerInteraction

	mu      sync.Mutex
	pending map[string]*brokerInteraction
	created map[string]recentBoard
	spent   map[string]time.Time

	rateMu    sync.Mutex
	lastToken time.Time
	tokens    float64
}

type brokerInteraction struct {
	full   *discordgo.Interaction // Host only. Holds Discord's reply credential.
	public *discordgo.Interaction
	born   time.Time

	mu                 sync.Mutex
	delivered          bool
	replied            bool
	deferred           bool
	finishAttempted    bool
	finished           bool
	createAttempted    bool
	createMayOmitImage bool
	created            string
}

type gatewayInteraction struct {
	full *discordgo.Interaction
	born time.Time
}

type recentBoard struct {
	channel string
	until   time.Time
}

func newBrokerService(discord directDiscord, botID string) *brokerService {
	return &brokerService{
		directDiscord: discord, botID: botID, key: discord.cfg.brokerKey,
		requests: make(chan struct{}, 8), poller: make(chan struct{}, 1),
		incoming: make(chan gatewayInteraction, 16), events: make(chan *brokerInteraction, 16),
		pending: make(map[string]*brokerInteraction), created: make(map[string]recentBoard),
		spent: make(map[string]time.Time), lastToken: time.Now(), tokens: 16,
	}
}

func runBroker(ctx context.Context, cfg options) error {
	session, botID, err := prepareDiscord(ctx, cfg)
	if err != nil {
		return err
	}
	listener, err := listenBroker(cfg.brokerSocket)
	if err != nil {
		return err
	}
	defer listener.Close()
	broker := newBrokerService(directDiscord{session: session, cfg: cfg}, botID)
	session.AddHandler(func(_ *discordgo.Session, event *discordgo.InteractionCreate) {
		select {
		case broker.incoming <- gatewayInteraction{full: event.Interaction, born: time.Now()}:
		default:
		}
	})
	if err := session.Open(); err != nil {
		return errors.New("could not connect the broker to the Discord Gateway")
	}
	defer session.Close()
	worker, cancel := context.WithCancel(ctx)
	defer cancel()
	go broker.readEvents(worker)
	server := &http.Server{
		Handler: broker.handler(), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 4 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 20 * time.Second, MaxHeaderBytes: 4 << 10,
		BaseContext: func(net.Listener) context.Context { return worker },
	}
	log.Print("Forever XP Discord broker ready.")
	return serveUntilCancelled(ctx, server, listener)
}

func (b *brokerService) handler() http.Handler {
	routes := http.NewServeMux()
	routes.HandleFunc("POST /v1/discord", b.dispatch)
	routes.HandleFunc("GET /v1/events", b.nextEvent)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+b.key)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		routes.ServeHTTP(w, r)
	})
}

func (b *brokerService) takeToken() bool {
	b.rateMu.Lock()
	defer b.rateMu.Unlock()
	now := time.Now()
	b.tokens = min(16, b.tokens+4*now.Sub(b.lastToken).Seconds())
	b.lastToken = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (b *brokerService) dispatch(w http.ResponseWriter, r *http.Request) {
	if !b.takeToken() {
		http.Error(w, "Broker request limit", http.StatusTooManyRequests)
		return
	}
	select {
	case b.requests <- struct{}{}:
		defer func() { <-b.requests }()
	default:
		http.Error(w, "Broker busy", http.StatusTooManyRequests)
		return
	}
	reader := json.NewDecoder(http.MaxBytesReader(w, r.Body, brokerBodyLimit))
	reader.DisallowUnknownFields()
	var request brokerRequest
	if err := reader.Decode(&request); err != nil || !errors.Is(reader.Decode(new(any)), io.EOF) {
		http.Error(w, "Invalid broker request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
	defer cancel()
	result, err := b.execute(ctx, request)
	if errors.Is(err, errBrokerScope) {
		http.Error(w, "Operation not allowed", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		result.Error = safeDiscordCode(err)
		w.WriteHeader(http.StatusBadGateway)
	}
	_ = json.NewEncoder(w).Encode(result)
}

func safeDiscordCode(err error) int {
	if errors.Is(err, errPublicChannel) {
		return brokerPublicChannel
	}
	for _, code := range []int{discordgo.ErrCodeUnknownMessage, discordgo.ErrCodeMissingPermissions} {
		if discordErrorCode(err, code) {
			return code
		}
	}
	return 0
}

func (b *brokerService) execute(ctx context.Context, request brokerRequest) (brokerResponse, error) {
	switch request.Operation {
	case "channels":
		if !validID(request.User) || !allowedPlayer(b.cfg.players, request.User) {
			return brokerResponse{}, errBrokerScope
		}
		channels, err := b.availableChannels(ctx, request.User)
		return brokerResponse{Channels: channels}, err
	case "reply", "finish":
		return brokerResponse{}, b.interactionReply(ctx, request)
	case "private", "edit", "create", "rollback", "milestone":
		if !b.cfg.channels[request.Channel] {
			return brokerResponse{}, errBrokerScope
		}
		return b.boardOperation(ctx, request)
	default:
		return brokerResponse{}, errBrokerScope
	}
}

func (b *brokerService) boardOperation(ctx context.Context, request brokerRequest) (brokerResponse, error) {
	channel, board := request.Channel, request.Board
	if request.Operation == "edit" || request.Operation == "create" {
		if !strings.HasPrefix(request.Text, boardTitle+"\n") || !boundedText(request.Text) || !validBoardImage(request.Image) {
			return brokerResponse{}, errBrokerScope
		}
	}
	if err := b.privateChannel(ctx, channel); err != nil || request.Operation == "private" {
		return brokerResponse{}, err
	}
	switch request.Operation {
	case "create":
		id, err := b.createFromInteraction(ctx, request)
		return brokerResponse{BoardID: id}, err
	case "rollback":
		return brokerResponse{}, b.rollbackBoard(ctx, channel, board)
	case "edit", "milestone":
		if err := b.confirmBoard(ctx, channel, board); err != nil {
			return brokerResponse{}, err
		}
	}
	if request.Operation == "edit" {
		attached, err := b.editBoard(ctx, channel, board, request.Text, request.Image)
		return brokerResponse{Attached: attached}, err
	}
	nonce, err := hex.DecodeString(request.Nonce)
	if err != nil || len(nonce) != 12 || !milestoneSpan.MatchString(request.Text) {
		return brokerResponse{}, errBrokerScope
	}
	return brokerResponse{}, b.sendMilestone(ctx, channel, board, request.Text, request.Nonce)
}

func (b *brokerService) confirmBoard(ctx context.Context, channel, board string) error {
	if !validID(board) {
		return errBrokerScope
	}
	message, err := b.session.ChannelMessage(channel, board, discordgo.WithContext(ctx))
	if err != nil {
		return err
	}
	if message == nil || message.ID != board || message.ChannelID != channel || message.Author == nil ||
		message.Author.ID != b.botID || !strings.HasPrefix(message.Content, boardTitle+"\n") || !hasBoardButtons(message) {
		return errBrokerScope
	}
	return nil
}

func hasBoardButtons(message *discordgo.Message) bool {
	if len(message.Components) != 1 {
		return false
	}
	row, ok := message.Components[0].(*discordgo.ActionsRow)
	// Existing boards still have the original two buttons until their first edit.
	if !ok || (len(row.Components) != 2 && len(row.Components) != 3) {
		return false
	}
	ids := []string{"xp:pair", refreshButtonID, levelRangeButton}
	for index, component := range row.Components {
		button, ok := component.(*discordgo.Button)
		if !ok || button.CustomID != ids[index] {
			return false
		}
	}
	return true
}

func (b *brokerService) createFromInteraction(ctx context.Context, request brokerRequest) (string, error) {
	event := b.getInteraction(request.Interaction)
	if event == nil {
		return "", errBrokerScope
	}
	event.mu.Lock()
	defer event.mu.Unlock()
	i := event.public
	if !event.delivered || !event.deferred || event.finished || i.ChannelID != request.Channel ||
		i.Type != discordgo.InteractionApplicationCommand || i.ApplicationCommandData().Name != boardCommand ||
		i.Member.Permissions&(discordgo.PermissionManageChannels|discordgo.PermissionAdministrator) == 0 {
		return "", errBrokerScope
	}
	if event.created != "" {
		return event.created, nil
	}
	if event.createAttempted && (!event.createMayOmitImage || len(request.Image) != 0) {
		return "", errBrokerScope
	}
	event.createAttempted = true
	board, err := b.createBoard(ctx, request.Channel, request.Interaction, request.Text, request.Image)
	event.createMayOmitImage = len(request.Image) != 0 && discordErrorCode(err, discordgo.ErrCodeMissingPermissions)
	if err == nil {
		if !validID(board) {
			return "", errBrokerUnavailable
		}
		event.created = board
		b.mu.Lock()
		b.created[board] = recentBoard{channel: request.Channel, until: time.Now().Add(30 * time.Second)}
		b.mu.Unlock()
	}
	return board, err
}

func (b *brokerService) rollbackBoard(ctx context.Context, channel, board string) error {
	b.mu.Lock()
	created, found := b.created[board]
	if found && created.channel == channel && time.Now().Before(created.until) {
		delete(b.created, board)
	} else {
		found = false
	}
	b.mu.Unlock()
	if !found {
		return errBrokerScope
	}
	return b.removeBoard(ctx, channel, board)
}

func (b *brokerService) sendMilestone(ctx context.Context, channel, board, levels, nonce string) error {
	b.mu.Lock()
	now := time.Now()
	if now.Sub(b.spent[channel]) < 30*time.Second {
		b.mu.Unlock()
		return errBrokerScope
	}
	b.spent[channel] = now
	b.mu.Unlock()
	if err := b.announce(ctx, channel, board, levels, nonce); err != nil {
		b.mu.Lock()
		delete(b.spent, channel)
		b.mu.Unlock()
		return err
	}
	return nil
}

func boundedText(text string) bool {
	return text != "" && len(text) <= 8000 && len(utf16.Encode([]rune(text))) <= 2000
}

func validBoardImage(image []byte) bool {
	if len(image) == 0 {
		return true
	}
	if len(image) > brokerImageLimit {
		return false
	}
	header, err := png.DecodeConfig(bytes.NewReader(image))
	return err == nil && header.Width > 0 && header.Width <= 2048 && header.Height > 0 && header.Height <= 2048
}

func (b *brokerService) interactionReply(ctx context.Context, request brokerRequest) error {
	event := b.getInteraction(request.Interaction)
	if event == nil {
		return errBrokerScope
	}
	event.mu.Lock()
	defer event.mu.Unlock()
	if !event.delivered {
		return errBrokerScope
	}
	if request.Operation == "reply" {
		if event.replied || time.Since(event.born) >= brokerAcknowledgeTime || !validTrackerReply(event.public, request.Reply) {
			return errBrokerScope
		}
		event.replied = true
		ack, cancel := context.WithDeadline(ctx, event.born.Add(brokerAcknowledgeTime))
		defer cancel()
		if err := b.reply(ack, event.full, *request.Reply); err != nil {
			return err
		}
		event.deferred = request.Reply.Deferred
		return nil
	}
	if !event.deferred || event.finished || !boundedText(request.Text) || !validBoardImage(request.Image) ||
		(len(request.Image) != 0 && (request.Board == "" || event.finishAttempted)) {
		return errBrokerScope
	}
	if request.Board != "" {
		if !canShowBoardPreview(event.public) {
			return errBrokerScope
		}
		if err := b.confirmBoard(ctx, event.full.ChannelID, request.Board); err != nil {
			return err
		}
	}
	event.finishAttempted = true
	err := b.finishReply(ctx, event.full, request.Text, request.Board, request.Image)
	// The app can retry once without a chart after Discord denies attachment permissions.
	event.finished = len(request.Image) == 0 || !discordErrorCode(err, discordgo.ErrCodeMissingPermissions)
	return err
}

func validTrackerReply(i *discordgo.Interaction, reply *trackerReply) bool {
	if reply == nil {
		return false
	}
	command, button := trackerAction(i)
	if reply.Deferred {
		return reply.Text == "" && !reply.PCLinks && !reply.ConfirmDisconnect && reply.Picker == nil &&
			(command == boardCommand || command == refreshCommand || button == refreshButtonID)
	}
	if !boundedText(reply.Text) {
		return false
	}
	if reply.PCLinks {
		return !reply.ConfirmDisconnect && reply.Picker == nil && (command == linkCommand || button == "xp:pair")
	}
	if reply.ConfirmDisconnect {
		return reply.Picker == nil && (button == pcLinksButton || button == legacyRevokeButton)
	}
	picker := reply.Picker
	if picker == nil {
		return true
	}
	pickerOpened := button == "xp:choose" || strings.HasPrefix(button, "xp:page:")
	if picker.LevelRange {
		pickerOpened = button == levelRangeButton || strings.HasPrefix(button, levelRangePagePrefix)
	}
	if !pickerOpened {
		return false
	}
	if picker.Page < 0 || picker.Page > 1000 || len(picker.Options) == 0 || len(picker.Options) > 25 {
		return false
	}
	for _, option := range picker.Options {
		if option.Name == "" || len(utf16.Encode([]rune(option.Name))) > 100 || !validCharacterChoice(option.ID) ||
			(option.Excluded && !picker.LevelRange) {
			return false
		}
	}
	return true
}

func canShowBoardPreview(i *discordgo.Interaction) bool {
	command, button := trackerAction(i)
	return command == refreshCommand || button == refreshButtonID
}

func trackerAction(i *discordgo.Interaction) (command, button string) {
	switch data := i.Data.(type) {
	case discordgo.ApplicationCommandInteractionData:
		return data.Name, ""
	case discordgo.MessageComponentInteractionData:
		return "", data.CustomID
	default:
		return "", ""
	}
}

func validCharacterChoice(id string) bool {
	// Catalog IDs are generated by the store, and only appear as select values.
	value, err := hex.DecodeString(id)
	return err == nil && len(value) == 12
}

func (b *brokerService) getInteraction(id string) *brokerInteraction {
	b.mu.Lock()
	defer b.mu.Unlock()
	event := b.pending[id]
	if event != nil && time.Since(event.born) < brokerInteractionTTL {
		return event
	}
	return nil
}

func (b *brokerService) nextEvent(w http.ResponseWriter, r *http.Request) {
	select {
	case b.poller <- struct{}{}:
		defer func() { <-b.poller }()
	default:
		http.Error(w, "Another event reader is active", http.StatusTooManyRequests)
		return
	}
	wait := time.NewTimer(brokerPollTime)
	defer wait.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-wait.C:
			w.WriteHeader(http.StatusNoContent)
			return
		case event := <-b.events:
			if time.Since(event.born) >= brokerAcknowledgeTime {
				continue
			}
			event.mu.Lock()
			event.delivered = true
			event.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(brokerResponse{Event: event.public})
			return
		}
	}
}

func (b *brokerService) readEvents(ctx context.Context) {
	cleanup := time.NewTicker(10 * time.Second)
	defer cleanup.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case interaction := <-b.incoming:
			b.acceptEvent(ctx, interaction)
		case now := <-cleanup.C:
			b.expireEvents(now)
		}
	}
}

func (b *brokerService) acceptEvent(ctx context.Context, interaction gatewayInteraction) {
	i, born := interaction.full, interaction.born
	public := b.sanitizeEvent(i)
	if public == nil || time.Since(born) >= brokerAcknowledgeTime || !b.takeToken() {
		return
	}
	lookup, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := b.privateChannel(lookup, i.ChannelID); err != nil {
		return
	}
	event := &brokerInteraction{full: i, public: public, born: born}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) >= 128 || b.pending[i.ID] != nil {
		return
	}
	select {
	case b.events <- event:
		b.pending[i.ID] = event
	default:
	}
}

func (b *brokerService) expireEvents(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, pending := range b.pending {
		if now.Sub(pending.born) >= brokerInteractionTTL {
			delete(b.pending, id)
		}
	}
	for id, board := range b.created {
		if !now.Before(board.until) {
			delete(b.created, id)
		}
	}
}

func (b *brokerService) sanitizeEvent(i *discordgo.Interaction) *discordgo.Interaction {
	if i == nil || i.AppID != b.botID || !validID(i.ID) || i.Token == "" || i.GuildID != b.cfg.guild ||
		!b.cfg.channels[i.ChannelID] || i.Member == nil || i.Member.User == nil ||
		!validID(i.Member.User.ID) || !allowedPlayer(b.cfg.players, i.Member.User.ID) {
		return nil
	}
	var data discordgo.InteractionData
	command, button := trackerAction(i)
	switch i.Type {
	case discordgo.InteractionApplicationCommand:
		clean := discordgo.ApplicationCommandInteractionData{Name: command}
		switch command {
		case boardCommand, refreshCommand, linkCommand:
		case ignoreCommand:
			option := cleanIgnoreOption(i.ApplicationCommandData().Options)
			if option == nil {
				return nil
			}
			clean.Options = []*discordgo.ApplicationCommandInteractionDataOption{option}
		default:
			return nil
		}
		data = clean
	case discordgo.InteractionMessageComponent:
		if i.Message == nil || i.Message.Author == nil || i.Message.Author.ID != b.botID {
			return nil
		}
		component, ok := i.Data.(discordgo.MessageComponentInteractionData)
		if !ok || !validTrackerButton(button, component.Values) {
			return nil
		}
		data = discordgo.MessageComponentInteractionData{CustomID: button, Values: component.Values}
	default:
		return nil
	}
	return &discordgo.Interaction{
		ID: i.ID, GuildID: i.GuildID, ChannelID: i.ChannelID, Type: i.Type, Data: data,
		Member: &discordgo.Member{Permissions: i.Member.Permissions, Nick: i.Member.Nick,
			User: &discordgo.User{ID: i.Member.User.ID, Username: i.Member.User.Username, GlobalName: i.Member.User.GlobalName}},
	}
}

func validTrackerButton(button string, values []string) bool {
	switch button {
	case "xp:pair", refreshButtonID, pcLinksButton, legacyRevokeButton, disconnectPCsButton, "xp:choose", "xp:clear", levelRangeButton:
		return len(values) == 0
	case "xp:select":
		return len(values) == 1 && validCharacterChoice(values[0])
	case levelRangeSelect:
		if len(values) != 1 {
			return false
		}
		_, _, ok := parseLevelRangeChoice(values[0])
		return ok
	default:
		_, legacy := pickerPage(button, "xp:page:")
		_, levelRange := pickerPage(button, levelRangePagePrefix)
		return (legacy || levelRange) && len(values) == 0
	}
}

func listenBroker(path string) (*net.UnixListener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("Discord broker path is occupied by a non-socket")
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return nil, errors.New("Discord broker socket is already active")
		}
		if err := removeStaleSocket(path, info, err); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, errors.New("could not inspect Discord broker socket")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New("could not open Discord broker socket")
	}
	if err := os.Chmod(path, 0660); err != nil {
		listener.Close()
		return nil, errors.New("could not configure Discord broker socket permissions")
	}
	return listener, nil
}

func removeStaleSocket(path string, previous os.FileInfo, dialErr error) error {
	if !errors.Is(dialErr, syscall.ECONNREFUSED) {
		return errors.New("could not authenticate the state of the Discord broker socket")
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(previous, current) || os.Remove(path) != nil {
		return errors.New("could not replace the stale Discord broker socket")
	}
	return nil
}

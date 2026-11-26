package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bwmarrin/discordgo"
)

const serverVersion = "0.2.8"

type options struct {
	token, guild, address, database string
	mode, brokerSocket, brokerKey   string
	channels, players               map[string]bool
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	cfg, err := loadOptions()
	if err == nil {
		err = runServer(ctx, cfg)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func loadOptions() (options, error) {
	cfg := options{
		guild:    strings.TrimSpace(os.Getenv("FOREVER_XP_DISCORD_GUILD")),
		address:  os.Getenv("FOREVER_XP_LISTEN"),
		database: os.Getenv("FOREVER_XP_DB"),
		mode:     os.Getenv("FOREVER_XP_MODE"),
	}
	if !validID(cfg.guild) {
		return options{}, errors.New("set FOREVER_XP_DISCORD_GUILD")
	}
	var err error
	cfg.channels, err = readIDs("FOREVER_XP_DISCORD_CHANNELS")
	if err != nil {
		return options{}, err
	}
	if strings.TrimSpace(os.Getenv("FOREVER_XP_DISCORD_USERS")) != "" {
		cfg.players, err = readIDs("FOREVER_XP_DISCORD_USERS")
		if err != nil {
			return options{}, err
		}
	}
	if err := cfg.configureDiscord(); err != nil {
		return options{}, err
	}
	if cfg.mode == "broker" {
		return cfg, nil
	}
	if cfg.address == "" {
		cfg.address = "127.0.0.1:8080"
	}
	if cfg.database == "" {
		cfg.database = "forever-xp.db"
	}
	host, _, err := net.SplitHostPort(cfg.address)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return options{}, errors.New("FOREVER_XP_LISTEN must be a loopback IP and port; use HTTPS in front for remote clients")
	}
	return cfg, nil
}

func (cfg *options) configureDiscord() error {
	tokenEnv := strings.TrimSpace(os.Getenv("FOREVER_XP_DISCORD_TOKEN"))
	tokenFile := os.Getenv("FOREVER_XP_DISCORD_TOKEN_FILE")
	switch cfg.mode {
	case "":
		if tokenEnv == "" {
			return errors.New("set FOREVER_XP_DISCORD_TOKEN for the local pilot")
		}
		cfg.token = tokenEnv
		return nil
	case "app":
		if tokenEnv != "" || tokenFile != "" {
			return errors.New("Discord credentials belong to the host broker")
		}
	case "broker":
		if tokenEnv != "" {
			return errors.New("set FOREVER_XP_DISCORD_TOKEN_FILE for the host broker")
		}
		token, err := readCredential(tokenFile, 512)
		if err != nil || token == "" || strings.ContainsAny(token, " \t\r\n") {
			return errors.New("read the Discord token from FOREVER_XP_DISCORD_TOKEN_FILE")
		}
		cfg.token = token
	default:
		return errors.New("FOREVER_XP_MODE must be app or broker for the hosted service")
	}
	if runtime.GOOS != "linux" {
		return errors.New("the hosted app and Discord broker require Linux")
	}
	cfg.brokerSocket = os.Getenv("FOREVER_XP_BROKER_SOCKET")
	if !filepath.IsAbs(cfg.brokerSocket) || len(cfg.brokerSocket) > 100 {
		return errors.New("set FOREVER_XP_BROKER_SOCKET to a short absolute socket path")
	}
	key, err := readCredential(os.Getenv("FOREVER_XP_BROKER_KEY_FILE"), 128)
	keyBytes, hexErr := hex.DecodeString(key)
	if err != nil || hexErr != nil || len(keyBytes) != 32 {
		return errors.New("FOREVER_XP_BROKER_KEY_FILE must contain a 32-byte hex key")
	}
	cfg.brokerKey = strings.ToLower(key)
	return nil
}

func readCredential(path string, limit int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return "", errors.New("invalid credential file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return "", errors.New("could not read credential")
	}
	return strings.TrimSpace(string(data)), nil
}

func readIDs(key string) (map[string]bool, error) {
	ids := make(map[string]bool)
	for _, id := range strings.Split(os.Getenv(key), ",") {
		id = strings.TrimSpace(id)
		if !validID(id) {
			return nil, fmt.Errorf("set %s to a comma-separated list of Discord IDs", key)
		}
		ids[id] = true
	}
	return ids, nil
}

func validID(id string) bool {
	n, err := strconv.ParseUint(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == id
}

func allowedPlayer(players map[string]bool, user string) bool {
	return user != "" && (len(players) == 0 || players[user])
}

func runServer(ctx context.Context, cfg options) error {
	if cfg.mode == "broker" {
		return runBroker(ctx, cfg)
	}
	data, err := openStore(cfg.database)
	if err != nil {
		return err
	}
	defer data.db.Close()
	if err := data.registerChannels(cfg.guild, cfg.channels); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.address)
	if err != nil {
		return fmt.Errorf("open device API: %w", err)
	}
	defer listener.Close()

	bot := &trackerBot{
		store: data, guild: cfg.guild, channels: cfg.channels, players: cfg.players,
		refresh: make(chan struct{}, 1), lastBoard: make(map[string]boardState),
	}
	worker, stop := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() {
		stop()
		workers.Wait()
	}()
	var transport discordTracker
	if cfg.mode == "app" {
		broker := newBrokerClient(cfg)
		transport = broker
		workers.Add(1)
		go func() {
			defer workers.Done()
			defer broker.http.CloseIdleConnections()
			broker.runEvents(worker, bot)
		}()
	} else {
		session, _, err := prepareDiscord(ctx, cfg)
		if err != nil {
			return err
		}
		transport = directDiscord{session: session, cfg: cfg}
		session.AddHandler(func(_ *discordgo.Session, event *discordgo.InteractionCreate) {
			bot.handle(worker, transport, event.Interaction)
		})
		if err := session.Open(); err != nil {
			return errors.New("could not connect to the Discord Gateway")
		}
		defer session.Close()
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		bot.runRefresh(worker, transport)
	}()
	bot.queueRefresh()

	api := &http.Server{
		DisableGeneralOptionsHandler: true,
		Handler: deviceAPI{
			store: data, players: cfg.players, refresh: bot.queueRefresh,
			channelsForUser: transport.availableChannels,
		}.handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 8 << 10,
	}
	log.Printf("Forever XP server %s device API listening on %s.", serverVersion, listener.Addr())
	return serveUntilCancelled(ctx, api, listener)
}

func serveUntilCancelled(ctx context.Context, server *http.Server, listener net.Listener) error {
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		defer server.Close()
		return server.Shutdown(shutdown)
	}
}

func prepareDiscord(ctx context.Context, cfg options) (*discordgo.Session, string, error) {
	session, err := discordgo.New("Bot " + cfg.token)
	if err != nil {
		return nil, "", errors.New("could not initialize Discord")
	}
	// Discord library diagnostic messages can include request URLs and Gateway payloads.
	session.LogLevel = -1
	session.Identify.Intents = discordgo.IntentGuilds
	session.Client.Timeout = 10 * time.Second
	if cfg.mode == "broker" {
		session.MaxRestRetries = 0
		session.ShouldRetryOnRateLimit = false
		session.Client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	user, err := session.User("@me", discordgo.WithContext(ctx))
	if err != nil || user == nil || !validID(user.ID) {
		return nil, "", errors.New("could not authenticate the Discord bot")
	}
	permissions := int64(discordgo.PermissionManageChannels)
	for _, command := range []*discordgo.ApplicationCommand{
		{Name: boardCommand, Description: "Set up the Forever XP roster in this private channel", DefaultMemberPermissions: &permissions},
		{Name: refreshCommand, Description: "Refresh the shared progress board and see the latest saved XP"},
		{Name: linkCommand, Description: "Get a private code to link this channel in Forever XP Setup"},
		{Name: ignoreCommand, Description: "Manage which characters count toward this board’s two-level gap", DefaultMemberPermissions: &permissions, Options: ignoreCommandOptions},
	} {
		if _, err := session.ApplicationCommandCreate(user.ID, cfg.guild, command, discordgo.WithContext(ctx)); err != nil {
			return nil, "", commandRegistrationError(err, user.ID, cfg.guild, command.Name)
		}
	}
	return session, user.ID, nil
}

func commandRegistrationError(err error, botID, guildID, command string) error {
	var rest *discordgo.RESTError
	if errors.As(err, &rest) && rest.Response != nil && rest.Response.StatusCode == http.StatusForbidden {
		params := url.Values{
			"client_id":            {botID},
			"guild_id":             {guildID},
			"disable_guild_select": {"true"},
			"integration_type":     {"0"},
			"scope":                {"bot applications.commands"},
			"permissions":          {"0"},
		}
		return fmt.Errorf("Discord accepted the bot token but denied /%s registration in the pilot server.\n"+
			"Open this link as a server manager to install or reauthorize the bot:\nhttps://discord.com/oauth2/authorize?%s\n"+
			"Give the bot access to the private pilot channel, then retry", command, params.Encode())
	}
	return fmt.Errorf("could not register /%s", command)
}

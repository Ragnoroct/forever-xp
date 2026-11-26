package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/bwmarrin/discordgo"
)

type trackerBot struct {
	store    *store
	guild    string
	channels map[string]bool
	players  map[string]bool

	refresh   chan struct{}
	boardMu   sync.Mutex
	lastBoard map[string]boardState
}

const (
	boardCommand         = "xp-board"
	refreshCommand       = "xp-refresh"
	linkCommand          = "xp-link"
	ignoreCommand        = "xp-ignore"
	pcLinksButton        = "xp:pc-links"
	legacyRevokeButton   = "xp:revoke"
	disconnectPCsButton  = "xp:revoke-confirm"
	levelRangeButton     = "xp:range"
	levelRangePagePrefix = "xp:range-page:"
	levelRangeSelect     = "xp:range-select"
)

type boardMode int

const (
	boardAutomatic boardMode = iota
	boardSetup
	boardRefresh
)

type boardPublication struct {
	messageID string
	content   string
	graphic   []byte
}

type boardState struct {
	rows    []rosterEntry
	deleted bool
}

var errPublicChannel = errors.New("the tracker channel must deny View Channel to @everyone")

func (b *trackerBot) queueRefresh() {
	select {
	case b.refresh <- struct{}{}:
	default:
	}
}

func (b *trackerBot) runRefresh(ctx context.Context, session discordTracker) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.refresh:
		case <-tick.C:
		}
		for channel := range b.channels {
			update, cancel := context.WithTimeout(ctx, 20*time.Second)
			_, err := b.publish(update, session, channel, boardAutomatic, "")
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Printf("update Discord board in %s: %T", channel, err)
			}
		}
	}
}

func (b *trackerBot) handle(lifetime context.Context, session discordTracker, i *discordgo.Interaction) {
	if i == nil {
		return
	}
	var command string
	if i.Type == discordgo.InteractionApplicationCommand {
		command = i.ApplicationCommandData().Name
		if command != boardCommand && command != refreshCommand && command != linkCommand && command != ignoreCommand {
			return
		}
	}
	if i.Type == discordgo.InteractionMessageComponent && !strings.HasPrefix(i.MessageComponentData().CustomID, "xp:") {
		return
	}
	if i.Type != discordgo.InteractionApplicationCommand && i.Type != discordgo.InteractionMessageComponent {
		return
	}
	ctx, cancel := context.WithTimeout(lifetime, 2500*time.Millisecond)
	defer cancel()
	if i.GuildID != b.guild || !b.channels[i.ChannelID] || i.Member == nil || i.Member.User == nil || !allowedPlayer(b.players, i.Member.User.ID) {
		respond(ctx, session, i, "This tracker is available to invited players in configured channels.")
		return
	}
	user := i.Member.User
	switch command {
	case boardCommand:
		b.answerBoardCommand(lifetime, ctx, session, i, boardSetup)
		return
	case refreshCommand:
		b.answerBoardCommand(lifetime, ctx, session, i, boardRefresh)
		return
	case linkCommand:
		b.linkChannel(ctx, session, i)
		return
	case ignoreCommand:
		b.manageLevelIgnores(ctx, session, i)
		return
	}
	data := i.MessageComponentData()
	if data.CustomID == refreshButtonID {
		b.answerBoardCommand(lifetime, ctx, session, i, boardRefresh)
		return
	}
	if data.CustomID == "xp:pair" {
		b.linkChannel(ctx, session, i)
		return
	}
	levelRange := data.CustomID == levelRangeButton || data.CustomID == levelRangeSelect ||
		strings.HasPrefix(data.CustomID, levelRangePagePrefix)
	openPCLinks := data.CustomID == pcLinksButton || data.CustomID == legacyRevokeButton
	if levelRange || openPCLinks || data.CustomID == disconnectPCsButton || len(b.players) == 0 {
		if err := session.privateChannel(ctx, i.ChannelID); err != nil {
			respond(ctx, session, i, "This tracker needs a private Discord channel.")
			return
		}
	}

	switch {
	case openPCLinks:
		sendReply(ctx, session, i, trackerReply{
			Text:              "## Disconnect all PCs?\n\nThis stops sync on every PC linked to your Discord account and expires unused link codes. Link each PC again to resume sync.",
			ConfirmDisconnect: true,
		})
	case data.CustomID == disconnectPCsButton:
		if err := b.store.revokePCs(ctx, user.ID); err != nil {
			respondError(ctx, session, i, err)
			return
		}
		respond(ctx, session, i, "All your linked PCs were disconnected. Unused link codes expired.")
	case data.CustomID == "xp:choose" || data.CustomID == levelRangeButton:
		b.showPicker(ctx, session, i, user.ID, 0, levelRange)
	case strings.HasPrefix(data.CustomID, "xp:page:") || strings.HasPrefix(data.CustomID, levelRangePagePrefix):
		prefix := "xp:page:"
		if levelRange {
			prefix = levelRangePagePrefix
		}
		page, ok := pickerPage(data.CustomID, prefix)
		if !ok {
			respond(ctx, session, i, "Open the character list again.")
			return
		}
		b.showPicker(ctx, session, i, user.ID, page, levelRange)
	case data.CustomID == levelRangeSelect:
		b.changeLevelRange(ctx, session, i, user.ID, data.Values)
	case data.CustomID == "xp:select" && len(data.Values) == 1:
		if err := b.store.selectCharacters(ctx, i.ChannelID, user.ID, data.Values, data.Values[0]); err != nil {
			if errors.Is(err, errConflict) {
				respond(ctx, session, i, "This character is already shared to another board. Choose where to share it in Forever XP Setup.")
				return
			}
			respondError(ctx, session, i, err)
			return
		}
		respond(ctx, session, i, "Character selected for this channel.")
		b.queueRefresh()
	case data.CustomID == "xp:clear":
		if err := b.store.selectCharacters(ctx, i.ChannelID, user.ID, nil, ""); err != nil {
			respondError(ctx, session, i, err)
			return
		}
		respond(ctx, session, i, "Your characters were removed from this channel.")
		b.queueRefresh()
	default:
		respond(ctx, session, i, "Open Choose character again.")
	}
}

func pickerPage(button, prefix string) (int, bool) {
	part, found := strings.CutPrefix(button, prefix)
	page, err := strconv.Atoi(part)
	return page, found && err == nil && page >= 0 && page <= 1000
}

func parseLevelRangeChoice(value string) (id string, exclude, ok bool) {
	action, id, found := strings.Cut(value, ":")
	return id, action == "exclude", found && (action == "include" || action == "exclude") && validCharacterChoice(id)
}

func (b *trackerBot) changeLevelRange(ctx context.Context, session discordTracker, i *discordgo.Interaction, owner string, values []string) {
	if len(values) != 1 {
		respond(ctx, session, i, "Open Level range again.")
		return
	}
	id, exclude, ok := parseLevelRangeChoice(values[0])
	if !ok {
		respond(ctx, session, i, "Open Level range again.")
		return
	}
	err := b.store.setLevelRangeExclusion(ctx, i.ChannelID, owner, id, exclude)
	switch {
	case errors.Is(err, errUntracked):
		respond(ctx, session, i, "Choose one of your characters shared to this board.")
	case err != nil:
		respondError(ctx, session, i, err)
	default:
		b.queueRefresh()
		if exclude {
			respond(ctx, session, i, "Character excluded from the level range. Its XP remains on the board.")
		} else {
			respond(ctx, session, i, "Character included in the level range.")
		}
	}
}

func (b *trackerBot) linkChannel(ctx context.Context, session discordTracker, i *discordgo.Interaction) {
	if err := session.privateChannel(ctx, i.ChannelID); err != nil {
		respond(ctx, session, i, "This tracker needs a private Discord channel.")
		return
	}
	now := time.Now()
	code, err := b.store.issueCode(ctx, i.ChannelID, i.Member.User.ID, i.Member.DisplayName(), now)
	if err != nil {
		respondError(ctx, session, i, err)
		return
	}
	message := fmt.Sprintf("## Link your PC to <#%s>\n\n```\n%s\n```\n\nIn **Forever XP Setup → Channel Links**, paste the code and click **Link Channel**.\n-# One-time code · Expires <t:%d:R>",
		i.ChannelID, code, now.Add(pairingCodeLifetime).Unix())
	sendReply(ctx, session, i, trackerReply{Text: message, PCLinks: true})
}

func (b *trackerBot) answerBoardCommand(lifetime, ctx context.Context, session discordTracker, i *discordgo.Interaction, mode boardMode) {
	if mode == boardSetup && i.Member.Permissions&(discordgo.PermissionManageChannels|discordgo.PermissionAdministrator) == 0 {
		respond(ctx, session, i, "Manage Channels permission is required to set up the roster.")
		return
	}
	if err := session.reply(ctx, i, trackerReply{Deferred: true}); err != nil {
		log.Printf("acknowledge Discord board command: %T", err)
		return
	}
	work, stop := context.WithTimeout(lifetime, 20*time.Second)
	board, err := b.publish(work, session, i.ChannelID, mode, i.ID)
	stop()
	var message string
	var boardLink string
	var graphic []byte
	switch {
	case board.messageID == "" && errors.Is(err, errPublicChannel):
		message = "The progress board needs a private Discord channel."
	case board.messageID == "" && err != nil:
		log.Printf("edit Discord board in %s: %T", i.ChannelID, err)
		message = "Could not update the progress board. Try again in a moment."
	case board.messageID == "":
		message = "Ask a channel manager to run `/xp-board` here to set up the progress board."
	default:
		if err != nil {
			log.Printf("refresh party milestone in %s: %T", i.ChannelID, err)
		}
		url := rosterURL(i.GuildID, i.ChannelID, board.messageID)
		message = "[Open the Forever XP progress board](" + url + ")"
		if mode == boardRefresh {
			message = board.content
			graphic = board.graphic
			boardLink = board.messageID
		}
	}
	reply, cancel := context.WithTimeout(lifetime, 5*time.Second)
	defer cancel()
	err = session.finishReply(reply, i, message, boardLink, graphic)
	if len(graphic) != 0 && discordErrorCode(err, discordgo.ErrCodeMissingPermissions) {
		err = session.finishReply(reply, i, message, boardLink, nil)
	}
	if err != nil {
		log.Printf("finish Discord board command: %T", err)
	}
}

func rosterURL(guild, channel, message string) string {
	return "https://discord.com/channels/" + guild + "/" + channel + "/" + message
}

func (b *trackerBot) showPicker(ctx context.Context, session discordTracker, i *discordgo.Interaction, owner string, page int, levelRange bool) {
	chars, err := b.store.characters(ctx, owner)
	if err != nil {
		respondError(ctx, session, i, err)
		return
	}
	message := "Choose the character to show in this channel."
	if levelRange {
		chars = slices.DeleteFunc(chars, func(c character) bool { return c.Channel != i.ChannelID })
		if len(chars) == 0 {
			respond(ctx, session, i, "Share a character to this board in Forever XP Setup to change its level range setting.")
			return
		}
		message = "Choose a character to include or exclude from the level range. Its XP stays on the board."
	} else if len(chars) == 0 {
		respond(ctx, session, i, "No characters from your PC yet. Link the PC and let WoW save once.")
		return
	}
	const limit = 25
	start := page * limit
	if start >= len(chars) {
		respond(ctx, session, i, "Open the character list again.")
		return
	}
	end := min(start+limit, len(chars))
	options := make([]pickerOption, 0, end-start)
	for _, c := range chars[start:end] {
		options = append(options, pickerOption{Name: c.Name, ID: c.ID, Excluded: levelRange && c.ExcludeFromLevelRange})
	}
	sendReply(ctx, session, i, trackerReply{
		Text:   message,
		Picker: &characterPicker{Options: options, Page: page, More: end < len(chars), LevelRange: levelRange},
	})
}

func respond(ctx context.Context, session discordTracker, i *discordgo.Interaction, content string) {
	sendReply(ctx, session, i, trackerReply{Text: content})
}

func sendReply(ctx context.Context, session discordTracker, i *discordgo.Interaction, reply trackerReply) {
	if err := session.reply(ctx, i, reply); err != nil {
		log.Printf("respond to Discord interaction: %T", err)
	}
}

func respondError(ctx context.Context, session discordTracker, i *discordgo.Interaction, err error) {
	log.Printf("process Discord interaction: %T", err)
	respond(ctx, session, i, "Forever XP could not save that change. Try again.")
}

func (b *trackerBot) publish(ctx context.Context, session discordTracker, channel string, mode boardMode, interactionID string) (boardPublication, error) {
	b.boardMu.Lock()
	defer b.boardMu.Unlock()
	var messageID string
	err := b.store.db.QueryRowContext(ctx, "SELECT discord_message_id FROM discord_boards WHERE discord_channel_id = ?", channel).Scan(&messageID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return boardPublication{}, err
	}
	if messageID == "" && mode != boardSetup {
		return boardPublication{}, nil
	}
	cached, cachedBefore := b.lastBoard[channel]
	if mode == boardAutomatic && cached.deleted {
		return boardPublication{}, nil // Discord confirmed that the shared message was deleted.
	}
	entries, err := b.store.roster(ctx, channel)
	if err != nil {
		return boardPublication{}, err
	}
	entries = slices.DeleteFunc(entries, func(row rosterEntry) bool { return !allowedPlayer(b.players, row.User) })
	party := measureParty(entries)
	content := renderRoster(entries)
	// The text roster can omit rows that still affect the chart's axis and reference.
	if mode == boardAutomatic && cachedBefore && slices.Equal(cached.rows, entries) {
		return boardPublication{messageID: messageID}, b.reportPartyProgress(ctx, session, channel, messageID, party)
	}
	if err := session.privateChannel(ctx, channel); err != nil {
		return boardPublication{}, err
	}
	graphic, err := prepareLevelChart(entries).graphic()
	if err != nil {
		log.Printf("draw Discord XP graphic in %s: %v", channel, err)
	}
	board := boardPublication{messageID: messageID, content: content, graphic: graphic}
	if messageID != "" {
		attached, err := session.editBoard(ctx, channel, messageID, content, graphic)
		if len(graphic) != 0 && discordErrorCode(err, discordgo.ErrCodeMissingPermissions) {
			log.Printf("Discord XP graphic needs Attach Files in %s.", channel)
			attached, err = session.editBoard(ctx, channel, messageID, content, nil)
		}
		if err == nil {
			if !cachedBefore || cached.deleted {
				log.Printf("Discord progress board ready: %s", rosterURL(b.guild, channel, messageID))
				if attached {
					log.Printf("Discord XP graphic attached in %s.", channel)
				}
			}
			b.lastBoard[channel] = boardState{rows: entries}
			return board, b.reportPartyProgress(ctx, session, channel, messageID, party)
		}
		if !discordErrorCode(err, discordgo.ErrCodeUnknownMessage) {
			return boardPublication{}, err
		}
		b.lastBoard[channel] = boardState{deleted: true}
		if mode != boardSetup {
			return boardPublication{}, nil
		}
	}
	message, err := session.createBoard(ctx, channel, interactionID, content, graphic)
	if len(graphic) != 0 && discordErrorCode(err, discordgo.ErrCodeMissingPermissions) {
		log.Printf("Discord XP graphic needs Attach Files in %s.", channel)
		message, err = session.createBoard(ctx, channel, interactionID, content, nil)
	}
	if err != nil {
		return boardPublication{}, err
	}
	_, err = b.store.db.ExecContext(ctx, `
		INSERT INTO discord_boards (discord_channel_id, discord_message_id) VALUES (?, ?)
		ON CONFLICT(discord_channel_id) DO UPDATE SET discord_message_id = excluded.discord_message_id`, channel, message)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = session.removeBoard(cleanup, channel, message)
		return boardPublication{}, err
	}
	b.lastBoard[channel] = boardState{rows: entries}
	board.messageID = message
	return board, b.reportPartyProgress(ctx, session, channel, message, party)
}

func discordErrorCode(err error, code int) bool {
	var safe brokerDiscordError
	if errors.As(err, &safe) {
		return int(safe) == code
	}
	var rest *discordgo.RESTError
	return errors.As(err, &rest) && rest.Message != nil && rest.Message.Code == code
}

func privateTrackerChannel(room *discordgo.Channel, guild string) bool {
	if room != nil && room.GuildID == guild && room.Type == discordgo.ChannelTypeGuildText {
		for _, rule := range room.PermissionOverwrites {
			if rule != nil && rule.ID == guild && rule.Type == discordgo.PermissionOverwriteTypeRole && rule.Deny&discordgo.PermissionViewChannel != 0 {
				return true
			}
		}
	}
	return false
}

var escapeMarkdown = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "~", "\\~", "`", "\\`", "<", "\\<", ">", "\\>", "[", "\\[")

func renderRoster(rows []rosterEntry) string {
	if len(rows) == 0 {
		return boardTitle + "\nChoose a character in Forever XP Setup to join this roster."
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Primary != b.Primary {
			return a.Primary
		}
		if (a.SavedAt == 0) != (b.SavedAt == 0) {
			return a.SavedAt != 0
		}
		return a.Level < b.Level
	})
	var board strings.Builder
	board.WriteString(boardTitle)
	size := len(utf16.Encode([]rune(board.String())))
	showedAlts := false
	for _, row := range rows {
		line := "\n\n"
		if !row.Primary && !showedAlts {
			line += "### Alts\n"
			showedAlts = true
		}
		line += "**" + escapeMarkdown.Replace(row.Name) + "**"
		details := "\n-# <@" + row.User + ">"
		switch {
		case row.IgnoreLevelGap:
			details += " · Ignored for level gap"
		case row.ExcludeFromLevelRange:
			details += " · Excluded from level range"
		}
		if row.SavedAt == 0 {
			details += " · Waiting for first WoW save"
		} else {
			line += fmt.Sprintf(" · Lv %d", row.Level)
			if row.MaxXP > 0 {
				line += fmt.Sprintf(" · **%.1f%% XP**", 100*float64(row.XP)/float64(row.MaxXP))
				details += " · " + formatXP(row.XP) + " / " + formatXP(row.MaxXP) + " XP"
			}
			details += fmt.Sprintf(" · Saved <t:%d:R>", row.SavedAt)
		}
		line += details
		size += len(utf16.Encode([]rune(line)))
		if size > 1900 {
			board.WriteString("\n… Additional linked characters")
			break
		}
		board.WriteString(line)
	}
	return board.String()
}

func formatXP(amount int) string {
	digits := strconv.Itoa(amount)
	var grouped strings.Builder
	for i := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			grouped.WriteByte(',')
		}
		grouped.WriteByte(digits[i])
	}
	return grouped.String()
}

package main

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
	"golang.org/x/text/cases"
)

const (
	addCharacterIgnore    = "add-character"
	removeCharacterIgnore = "remove-character"
	addPlayerIgnore       = "add-player"
	removePlayerIgnore    = "remove-player"
	listLevelIgnores      = "list"
	maxCharacterName      = 60
	ignoreRulesPerPage    = 12
)

var ignoreCommandOptions = []*discordgo.ApplicationCommandOption{
	ignoreTargetOption(addCharacterIgnore, "Ignore characters matching a WoW name on this board", "name", "Full character name as shown on the board", discordgo.ApplicationCommandOptionString),
	ignoreTargetOption(addPlayerIgnore, "Ignore a Discord user’s characters on this board", "user", "Select the Discord account by username", discordgo.ApplicationCommandOptionUser),
	ignoreTargetOption(removeCharacterIgnore, "Remove an ignored character name from this board", "name", "Full name entered when ignoring the character", discordgo.ApplicationCommandOptionString),
	ignoreTargetOption(removePlayerIgnore, "Remove an ignored Discord user from this board", "user", "Select the Discord account by username", discordgo.ApplicationCommandOptionUser),
	{
		Type: discordgo.ApplicationCommandOptionSubCommand, Name: listLevelIgnores, Description: "List this board’s level gap ignore rules",
		Options: []*discordgo.ApplicationCommandOption{
			{Type: discordgo.ApplicationCommandOptionInteger, Name: "page", Description: "Page number (starts at 1)", MaxValue: math.MaxInt32},
		},
	},
}

func ignoreTargetOption(name, description, option, optionDescription string, kind discordgo.ApplicationCommandOptionType) *discordgo.ApplicationCommandOption {
	target := &discordgo.ApplicationCommandOption{Type: kind, Name: option, Description: optionDescription, Required: true}
	if kind == discordgo.ApplicationCommandOptionString {
		target.MaxLength = maxCharacterName
	}
	return &discordgo.ApplicationCommandOption{
		Type: discordgo.ApplicationCommandOptionSubCommand, Name: name, Description: description,
		Options: []*discordgo.ApplicationCommandOption{target},
	}
}

func cleanIgnoreOption(options []*discordgo.ApplicationCommandInteractionDataOption) *discordgo.ApplicationCommandInteractionDataOption {
	if len(options) != 1 || options[0] == nil {
		return nil
	}
	subcommand := options[0]
	if subcommand.Type != discordgo.ApplicationCommandOptionSubCommand || subcommand.Value != nil || subcommand.Focused {
		return nil
	}
	index := slices.IndexFunc(ignoreCommandOptions, func(known *discordgo.ApplicationCommandOption) bool {
		return known.Name == subcommand.Name
	})
	if index == -1 {
		return nil
	}
	expected := ignoreCommandOptions[index].Options[0]
	clean := &discordgo.ApplicationCommandInteractionDataOption{Type: subcommand.Type, Name: subcommand.Name}
	if len(subcommand.Options) == 0 && !expected.Required {
		return clean
	}
	if len(subcommand.Options) != 1 || subcommand.Options[0] == nil {
		return nil
	}
	input := subcommand.Options[0]
	if input.Type != expected.Type || input.Name != expected.Name || len(input.Options) != 0 || input.Focused {
		return nil
	}
	value := input.Value
	switch input.Type {
	case discordgo.ApplicationCommandOptionString:
		name, ok := input.Value.(string)
		if !ok || len(name) > maxCharacterName*utf8.UTFMax {
			return nil
		}
		name = strings.TrimSpace(name)
		if !validCharacterName(name) {
			return nil
		}
		value = name
	case discordgo.ApplicationCommandOptionUser:
		id, ok := input.Value.(string)
		if !ok || !validID(id) {
			return nil
		}
	case discordgo.ApplicationCommandOptionInteger:
		page, ok := input.Value.(float64)
		if !ok || !(page >= 1 && page <= expected.MaxValue) || page != math.Trunc(page) {
			return nil
		}
	default:
		return nil
	}
	clean.Options = []*discordgo.ApplicationCommandInteractionDataOption{{Type: input.Type, Name: input.Name, Value: value}}
	return clean
}

func validCharacterName(name string) bool {
	return name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= maxCharacterName && strings.IndexFunc(name, unicode.IsControl) < 0
}

var foldCharacterName = cases.Fold()

func characterNameKey(name string) string {
	return foldCharacterName.String(strings.TrimSpace(name))
}

type levelIgnoreRule struct {
	kind, value string
}

func (rule levelIgnoreRule) label() string {
	if rule.kind == "player" {
		return "Discord user <@" + rule.value + ">"
	}
	return "Character **" + escapeMarkdown.Replace(rule.value) + "**"
}

func (s *store) changeLevelIgnore(ctx context.Context, channel string, rule levelIgnoreRule, add bool) (bool, error) {
	key := rule.value
	if rule.kind == "character" {
		key = characterNameKey(rule.value)
	}
	if add {
		result, err := s.db.ExecContext(ctx, `
			INSERT INTO discord_level_ignores (discord_channel_id, kind, rule_key, value) VALUES (?, ?, ?, ?)
			ON CONFLICT (discord_channel_id, kind, rule_key) DO NOTHING`, channel, rule.kind, key, rule.value)
		if err != nil {
			return false, err
		}
		changed, err := result.RowsAffected()
		return changed != 0, err
	}
	result, err := s.db.ExecContext(ctx, `
		DELETE FROM discord_level_ignores WHERE discord_channel_id = ? AND kind = ? AND rule_key = ?`, channel, rule.kind, key)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed != 0, err
}

func (s *store) levelIgnores(ctx context.Context, channel string, page int64) ([]levelIgnoreRule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT kind, value FROM discord_level_ignores
		WHERE discord_channel_id = ?
		ORDER BY kind, rule_key
		LIMIT ? OFFSET ?`, channel, ignoreRulesPerPage+1, (page-1)*ignoreRulesPerPage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []levelIgnoreRule
	for rows.Next() {
		var rule levelIgnoreRule
		if err := rows.Scan(&rule.kind, &rule.value); err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

func (b *trackerBot) manageLevelIgnores(ctx context.Context, session discordTracker, i *discordgo.Interaction) {
	if i.Member.Permissions&(discordgo.PermissionManageChannels|discordgo.PermissionAdministrator) == 0 {
		respond(ctx, session, i, "Manage Channels permission is required to edit level gap ignores.")
		return
	}
	if err := session.privateChannel(ctx, i.ChannelID); err != nil {
		respond(ctx, session, i, "This tracker needs a private Discord channel.")
		return
	}
	command := cleanIgnoreOption(i.ApplicationCommandData().Options)
	if command == nil {
		respond(ctx, session, i, "Choose a character name or Discord user with `/xp-ignore`.")
		return
	}
	if command.Name == listLevelIgnores {
		page := int64(1)
		if len(command.Options) != 0 {
			page = command.Options[0].IntValue()
		}
		b.listLevelIgnores(ctx, session, i, page)
		return
	}
	target := command.Options[0]
	rule := levelIgnoreRule{kind: "character", value: target.Value.(string)}
	if target.Type == discordgo.ApplicationCommandOptionUser {
		rule.kind = "player"
	}
	add := command.Name == addCharacterIgnore || command.Name == addPlayerIgnore
	changed, err := b.store.changeLevelIgnore(ctx, i.ChannelID, rule, add)
	if err != nil {
		respondError(ctx, session, i, err)
		return
	}
	if changed {
		b.queueRefresh()
	}
	message := "%s has no matching level gap rule on this board."
	switch {
	case add && changed:
		message = "%s is now ignored for the level gap on this board."
	case add:
		message = "%s already has a level gap ignore rule on this board."
	case changed:
		message = "Removed the level gap ignore rule for %s on this board."
	}
	respond(ctx, session, i, fmt.Sprintf(message, rule.label()))
}

func (b *trackerBot) listLevelIgnores(ctx context.Context, session discordTracker, i *discordgo.Interaction, page int64) {
	rules, err := b.store.levelIgnores(ctx, i.ChannelID, page)
	if err != nil {
		respondError(ctx, session, i, err)
		return
	}
	if len(rules) == 0 {
		if page == 1 {
			respond(ctx, session, i, "This board has no level gap ignore rules.")
		} else {
			respond(ctx, session, i, "No level gap ignores on this page. Run `/xp-ignore list` to start over.")
		}
		return
	}
	var text strings.Builder
	text.WriteString("## Level gap ignores")
	if page > 1 {
		fmt.Fprintf(&text, " · Page %d", page)
	}
	for _, rule := range rules[:min(ignoreRulesPerPage, len(rules))] {
		text.WriteString("\n- " + rule.label())
	}
	if len(rules) > ignoreRulesPerPage {
		fmt.Fprintf(&text, "\n\nRun `/xp-ignore list page:%d` to see more.", page+1)
	}
	respond(ctx, session, i, text.String())
}

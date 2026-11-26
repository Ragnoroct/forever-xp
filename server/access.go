package main

import (
	"context"
	"errors"
	"sort"

	"github.com/bwmarrin/discordgo"
)

type trackingChannel struct {
	ID      string `json:"channel_id"`
	Name    string `json:"name"`
	Primary string `json:"primary_character_id"`
}

func (d directDiscord) availableChannels(ctx context.Context, user string) ([]trackingChannel, error) {
	session, cfg := d.session, d.cfg
	request := discordgo.WithContext(ctx)
	member, err := session.GuildMember(cfg.guild, user, request)
	if err != nil {
		var rest *discordgo.RESTError
		if errors.As(err, &rest) && rest.Message != nil && rest.Message.Code == discordgo.ErrCodeUnknownMember {
			return []trackingChannel{}, nil
		}
		return nil, err
	}
	guild, err := session.Guild(cfg.guild, request)
	if err != nil {
		return nil, err
	}
	rooms, err := session.GuildChannels(cfg.guild, request)
	if err != nil {
		return nil, err
	}
	// Evaluate the member's current role and channel permissions together.
	guild.Members, guild.Channels = []*discordgo.Member{member}, rooms
	state := discordgo.NewState()
	if err := state.GuildAdd(guild); err != nil {
		return nil, err
	}
	result := []trackingChannel{}
	for _, room := range rooms {
		if !cfg.channels[room.ID] || !privateTrackerChannel(room, cfg.guild) {
			continue
		}
		permissions, err := state.UserChannelPermissions(user, room.ID)
		if err != nil {
			return nil, err
		}
		if permissions&discordgo.PermissionViewChannel != 0 {
			result = append(result, trackingChannel{ID: room.ID, Name: room.Name})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

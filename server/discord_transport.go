package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bwmarrin/discordgo"
)

type discordTracker interface {
	availableChannels(context.Context, string) ([]trackingChannel, error)
	privateChannel(context.Context, string) error
	reply(context.Context, *discordgo.Interaction, trackerReply) error
	finishReply(context.Context, *discordgo.Interaction, string, string, []byte) error
	editBoard(context.Context, string, string, string, []byte) (bool, error)
	createBoard(context.Context, string, string, string, []byte) (string, error)
	removeBoard(context.Context, string, string) error
	announce(context.Context, string, string, string, string) error
}

type trackerReply struct {
	Text              string           `json:"text,omitempty"`
	Deferred          bool             `json:"deferred,omitempty"`
	PCLinks           bool             `json:"pc_links,omitempty"`
	ConfirmDisconnect bool             `json:"confirm_disconnect,omitempty"`
	Picker            *characterPicker `json:"picker,omitempty"`
}

type characterPicker struct {
	Options    []pickerOption `json:"options"`
	Page       int            `json:"page"`
	More       bool           `json:"more"`
	LevelRange bool           `json:"level_range,omitempty"`
}

type pickerOption struct {
	Name     string `json:"name"`
	ID       string `json:"id"`
	Excluded bool   `json:"excluded,omitempty"`
}

const (
	boardTitle      = "## Forever XP"
	refreshButtonID = "xp:gap"
)

func refreshLevelsButton() discordgo.Button {
	return discordgo.Button{CustomID: refreshButtonID, Label: "Refresh levels", Style: discordgo.SecondaryButton}
}

func boardControls() []discordgo.MessageComponent {
	return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
		discordgo.Button{CustomID: "xp:pair", Label: "Link Channel", Style: discordgo.SecondaryButton},
		refreshLevelsButton(),
		discordgo.Button{CustomID: levelRangeButton, Label: "Level range", Style: discordgo.SecondaryButton},
	}}}
}

func replyControls(data trackerReply) []discordgo.MessageComponent {
	if data.PCLinks {
		return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{CustomID: pcLinksButton, Label: "PC links", Style: discordgo.SecondaryButton},
		}}}
	}
	if data.ConfirmDisconnect {
		return []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{CustomID: disconnectPCsButton, Label: "Disconnect all PCs", Style: discordgo.DangerButton},
		}}}
	}
	if data.Picker == nil {
		return nil
	}
	picker := data.Picker
	selectID, placeholder, pagePrefix := "xp:select", "Choose character", "xp:page:"
	var buttons []discordgo.MessageComponent
	if picker.LevelRange {
		selectID, placeholder, pagePrefix = levelRangeSelect, "Change a character’s level range setting", levelRangePagePrefix
	} else {
		buttons = append(buttons, discordgo.Button{CustomID: "xp:clear", Label: "Stop tracking here", Style: discordgo.SecondaryButton})
	}
	options := make([]discordgo.SelectMenuOption, 0, len(picker.Options))
	for _, option := range picker.Options {
		entry := discordgo.SelectMenuOption{Label: option.Name, Value: option.ID}
		if picker.LevelRange {
			entry.Value, entry.Description = "exclude:"+option.ID, "Exclude from level range"
			if option.Excluded {
				entry.Value, entry.Description = "include:"+option.ID, "Include in level range"
			}
		}
		options = append(options, entry)
	}
	if picker.Page > 0 {
		buttons = append(buttons, discordgo.Button{CustomID: fmt.Sprintf("%s%d", pagePrefix, picker.Page-1), Label: "Previous", Style: discordgo.SecondaryButton})
	}
	if picker.More {
		buttons = append(buttons, discordgo.Button{CustomID: fmt.Sprintf("%s%d", pagePrefix, picker.Page+1), Label: "Next", Style: discordgo.SecondaryButton})
	}
	controls := []discordgo.MessageComponent{
		discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.SelectMenu{MenuType: discordgo.StringSelectMenu, CustomID: selectID, Placeholder: placeholder, MaxValues: 1, Options: options},
		}},
	}
	if len(buttons) != 0 {
		controls = append(controls, discordgo.ActionsRow{Components: buttons})
	}
	return controls
}

type directDiscord struct {
	session *discordgo.Session
	cfg     options
}

func (d directDiscord) privateChannel(ctx context.Context, channel string) error {
	room, err := d.session.Channel(channel, discordgo.WithContext(ctx))
	if err != nil {
		return err
	}
	if !privateTrackerChannel(room, d.cfg.guild) {
		return errPublicChannel
	}
	return nil
}

func (d directDiscord) reply(ctx context.Context, interaction *discordgo.Interaction, reply trackerReply) error {
	response := &discordgo.InteractionResponse{
		Type: discordgo.InteractionResponseChannelMessageWithSource,
		Data: &discordgo.InteractionResponseData{
			Content: reply.Text, Components: replyControls(reply), Flags: discordgo.MessageFlagsEphemeral,
			AllowedMentions: &discordgo.MessageAllowedMentions{},
		},
	}
	if reply.Deferred {
		response.Type = discordgo.InteractionResponseDeferredChannelMessageWithSource
		response.Data = &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral}
		if refreshesPrivatePreview(interaction) {
			response.Type = discordgo.InteractionResponseDeferredMessageUpdate
			response.Data = nil
		}
	}
	return d.session.InteractionRespond(interaction, response, discordgo.WithContext(ctx))
}

func (d directDiscord) finishReply(ctx context.Context, interaction *discordgo.Interaction, content, board string, image []byte) error {
	edit := &discordgo.WebhookEdit{
		Content: &content, AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
	inPlace := refreshesPrivatePreview(interaction)
	if len(image) != 0 || inPlace {
		edit.Files, edit.Attachments = progressImageFile(image), progressImageAttachments(image)
	}
	var buttons []discordgo.MessageComponent
	if board != "" {
		url := rosterURL(interaction.GuildID, interaction.ChannelID, board)
		buttons = append(buttons, discordgo.Button{Label: "Open shared board", Style: discordgo.LinkButton, URL: url})
	}
	if board != "" || inPlace {
		buttons = append(buttons, refreshLevelsButton())
		edit.Components = &[]discordgo.MessageComponent{discordgo.ActionsRow{Components: buttons}}
	}
	_, err := d.session.InteractionResponseEdit(interaction, edit, discordgo.WithContext(ctx))
	return err
}

func refreshesPrivatePreview(interaction *discordgo.Interaction) bool {
	if interaction.Type != discordgo.InteractionMessageComponent || interaction.Message == nil ||
		interaction.Message.Flags&discordgo.MessageFlagsEphemeral == 0 || interaction.Message.Author == nil ||
		interaction.Message.Author.ID != interaction.AppID {
		return false
	}
	_, button := trackerAction(interaction)
	return button == refreshButtonID
}

func (d directDiscord) editBoard(ctx context.Context, channel, id, content string, image []byte) (bool, error) {
	controls := boardControls()
	edit := &discordgo.MessageEdit{
		ID: id, Channel: channel, Content: &content, Components: &controls,
		AllowedMentions: &discordgo.MessageAllowedMentions{},
		Files:           progressImageFile(image), Attachments: progressImageAttachments(image),
	}
	updated, err := d.session.ChannelMessageEditComplex(edit, discordgo.WithContext(ctx))
	if err != nil {
		return false, err
	}
	for _, attachment := range updated.Attachments {
		if attachment.Filename == progressImageName {
			return true, nil
		}
	}
	return false, nil
}

func (d directDiscord) createBoard(ctx context.Context, channel, _ string, content string, image []byte) (string, error) {
	newMessage := &discordgo.MessageSend{
		Content: content, Components: boardControls(), Files: progressImageFile(image),
		AllowedMentions: &discordgo.MessageAllowedMentions{},
	}
	message, err := d.session.ChannelMessageSendComplex(channel, newMessage, discordgo.WithContext(ctx))
	if err != nil {
		return "", err
	}
	return message.ID, nil
}

func (d directDiscord) removeBoard(ctx context.Context, channel, id string) error {
	return d.session.ChannelMessageDelete(channel, id, discordgo.WithContext(ctx))
}

func (d directDiscord) announce(ctx context.Context, channel, board, levels, nonce string) error {
	content := fmt.Sprintf("Party levels are within two of each other again (%s).\n[View party levels](%s)",
		levels, rosterURL(d.cfg.guild, channel, board))
	// Discord uses the nonce to deduplicate retries of the same milestone.
	alert := struct {
		discordgo.MessageSend
		Nonce        string `json:"nonce"`
		EnforceNonce bool   `json:"enforce_nonce"`
	}{
		MessageSend: discordgo.MessageSend{Content: content, AllowedMentions: &discordgo.MessageAllowedMentions{}},
		Nonce:       nonce, EnforceNonce: true,
	}
	endpoint := discordgo.EndpointChannelMessages(channel)
	_, err := d.session.RequestWithBucketID(http.MethodPost, endpoint, alert, endpoint, discordgo.WithContext(ctx))
	return err
}

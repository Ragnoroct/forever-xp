//go:build setupdemo

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	pilotResultMessage = 0x8011 // WM_APP + 17
	pilotChannelID     = 110
	pilotCharacterID   = 111
)

const pilotSyncNotice = "Keep this window open to sync."

type pilotSelection struct {
	channel, character string
}

type pilotWindowEvent struct {
	generation uint64
	pairing    bool
	identity   pilotIdentity
	channels   []pilotChannel
	choices    []pilotChoice
	selection  *pilotSelection
	status     string
	err        error
}

func (w *setupWindow) beginPilotWork() (context.Context, uint64) {
	if w.pilotStop != nil {
		w.pilotStop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.pilotContext, w.pilotStop = ctx, cancel
	w.pilotGeneration++
	return ctx, w.pilotGeneration
}

func (w *setupWindow) sendPilotEvent(ctx context.Context, event pilotWindowEvent) {
	select {
	case w.pilotInbox <- event:
		user32.NewProc("PostMessageW").Call(w.window, pilotResultMessage, 0, 0)
	case <-ctx.Done():
	}
}

func (w *setupWindow) resetPilot() {
	w.beginPilotWork()
	forgetPilotIdentity(w.pilot.base)
	w.linked = false
	w.identity = pilotIdentity{}
	w.channels, w.characterChoices = nil, nil
	w.selectionPending = false
	w.pilotUnavailable = false
	w.showTrackingControls(false)
	user32.NewProc("EnableWindow").Call(w.link, 1)
	user32.NewProc("EnableWindow").Call(w.code, 1)
	sendMessage.Call(w.code, 0x1501, 1, uintptr(wide("Paste one-time code")))
	setText.Call(w.code, uintptr(wide("")))
	setText.Call(w.link, uintptr(wide("&Link PC")))
	setText.Call(w.instructions, uintptr(wide("Use Link PC on your Discord board to get a code.")))
	setText.Call(w.notice, uintptr(wide(w.defaultNotice())))
	w.refreshStatus()
}

func (w *setupWindow) showTrackingControls(visible bool) {
	show, showCode := uintptr(0), uintptr(5)
	if visible {
		show, showCode = 5, 0
	}
	for _, control := range []uintptr{w.channelLabel, w.channelList, w.characterLabel, w.characterList} {
		user32.NewProc("ShowWindow").Call(control, show)
	}
	user32.NewProc("ShowWindow").Call(w.code, showCode)
	user32.NewProc("ShowWindow").Call(w.codeLabel, showCode)
	user32.NewProc("InvalidateRect").Call(w.window, 0, 0)
}

func (w *setupWindow) pairPilot() {
	if w.linked {
		w.savePilotSelection()
		return
	}
	var input [24]uint16
	getText.Call(w.code, uintptr(unsafe.Pointer(&input[0])), uintptr(len(input)))
	code := strings.TrimSpace(syscall.UTF16ToString(input[:]))
	if len(strings.ReplaceAll(code, "-", "")) != 16 {
		setText.Call(w.notice, uintptr(wide("Paste the one-time code from Discord.")))
		return
	}
	ctx, generation := w.beginPilotWork()
	setText.Call(w.notice, uintptr(wide("Checking the code…")))
	user32.NewProc("EnableWindow").Call(w.link, 0)
	user32.NewProc("EnableWindow").Call(w.code, 0)
	go func() {
		identity, err := w.pilot.pair(ctx, code)
		w.sendPilotEvent(ctx, pilotWindowEvent{generation: generation, pairing: true, identity: identity, err: err})
	}()
}

func (w *setupWindow) applyPilotEvent(event pilotWindowEvent) {
	if event.generation != w.pilotGeneration {
		return
	}
	if event.pairing {
		w.finishPilotPair(event)
		return
	}
	if errors.Is(event.err, errPilotUnauthorized) {
		w.resetPilot()
		setText.Call(w.notice, uintptr(wide("This PC was disconnected. Get a new code in Discord.")))
		return
	}
	if event.selection != nil {
		w.finishPilotSelection(event)
		return
	}
	if event.err != nil {
		w.pilotUnavailable = true
		if w.channels == nil {
			comboPlaceholder(w.channelList, "Unavailable")
			comboPlaceholder(w.characterList, "Unavailable")
		}
		w.updatePilotControls()
		setText.Call(w.notice, uintptr(wide("Forever XP server unavailable. Retrying…")))
		setText.Call(w.syncStatus, uintptr(wide("")))
		return
	}
	if w.pilotUnavailable {
		w.pilotUnavailable = false
		setText.Call(w.notice, uintptr(wide(pilotSyncNotice)))
	}
	w.updatePilotLists(event)
	w.updatePilotControls()
	status := event.status
	if w.channels != nil && len(w.channels) == 0 {
		status = "Ask your party for access to a Forever XP channel."
	}
	setText.Call(w.syncStatus, uintptr(wide(status)))
}

func (w *setupWindow) finishPilotPair(event pilotWindowEvent) {
	user32.NewProc("EnableWindow").Call(w.link, 1)
	if event.err != nil {
		user32.NewProc("EnableWindow").Call(w.code, 1)
		message := "Couldn’t reach Forever XP. Try again shortly."
		if errors.Is(event.err, errPilotUnauthorized) {
			message = "Code expired or already used. Get a new one in Discord."
		}
		setText.Call(w.notice, uintptr(wide(message)))
		return
	}
	prompt := fmt.Sprintf("Link this PC to %s on Discord?", event.identity.Name)
	result, _, _ := user32.NewProc("MessageBoxW").Call(w.window, uintptr(wide(prompt)), uintptr(wide("Confirm Discord account")), 0x124)
	if result != 6 { // IDYES
		w.resetPilot()
		setText.Call(w.notice, uintptr(wide("Get a fresh code to link a different account.")))
		return
	}
	err := rememberPilotIdentity(w.pilot.base, event.identity)
	w.activatePilot(event.identity)
	if err != nil {
		setText.Call(w.notice, uintptr(wide("Linked for this session. Windows could not save the link.")))
	}
}

func (w *setupWindow) restorePilot() {
	identity, err := readPilotIdentity(w.pilot.base)
	if err == nil {
		w.activatePilot(identity)
	} else if !errors.Is(err, os.ErrNotExist) {
		setText.Call(w.notice, uintptr(wide("Get a new code to restore your PC link.")))
	}
}

func (w *setupWindow) activatePilot(identity pilotIdentity) {
	w.identity, w.linked = identity, true
	setText.Call(w.instructions, uintptr(wide("Linked to "+w.identity.Name)))
	setText.Call(w.code, uintptr(wide("")))
	w.showTrackingControls(true)
	setText.Call(w.link, uintptr(wide("&Save")))
	setText.Call(w.notice, uintptr(wide(pilotSyncNotice)))
	w.startPilotSync()
}

func (w *setupWindow) startPilotSync() {
	ctx, generation := w.beginPilotWork()
	w.selectionPending = false
	w.pilotUnavailable = false
	w.channels, w.characterChoices = nil, nil
	comboPlaceholder(w.channelList, "Connecting…")
	comboPlaceholder(w.characterList, "Loading…")
	w.updatePilotControls()
	if w.root == "" {
		comboPlaceholder(w.channelList, "Setup needed")
		comboPlaceholder(w.characterList, "Choose WoW folder")
		setText.Call(w.syncStatus, uintptr(wide("Choose your WoW folder to find characters.")))
		return
	}
	setText.Call(w.syncStatus, uintptr(wide("Checking for saved characters…")))
	root, token := w.root, w.identity.Token
	go func() {
		state := pilotSyncState{sent: make(map[string]snapshot)}
		channelsLoaded := false
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for ctx.Err() == nil {
			status, err := w.pilot.sync(ctx, root, token, &state)
			var channels []pilotChannel
			if err == nil && !channelsLoaded {
				channels, err = w.pilot.channels(ctx, token)
				channelsLoaded = err == nil
			}
			w.sendPilotEvent(ctx, pilotWindowEvent{generation: generation, status: status, err: err, choices: state.choices, channels: channels})
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func comboPlaceholder(control uintptr, label string) {
	sendMessage.Call(control, 0x014B, 0, 0)
	sendMessage.Call(control, 0x0143, 0, uintptr(wide(label)))
	sendMessage.Call(control, 0x014E, 0, 0)
}

func comboSelection(handle uintptr) int {
	index, _, _ := sendMessage.Call(handle, 0x0147, 0, 0)
	return int(index)
}

func (w *setupWindow) updatePilotLists(event pilotWindowEvent) {
	channelsChanged := event.channels != nil
	choicesChanged := event.choices != nil && !slices.Equal(w.characterChoices, event.choices)
	if !channelsChanged && !choicesChanged {
		return
	}
	channelIndex, characterIndex := comboSelection(w.channelList), comboSelection(w.characterList)
	draft, hasDraft := "", !channelsChanged && characterIndex == 0 && len(w.characterChoices) > 0
	if characterIndex > 0 && characterIndex <= len(w.characterChoices) {
		draft, hasDraft = w.characterChoices[characterIndex-1].ID, !channelsChanged
	}
	if choicesChanged {
		w.characterChoices = event.choices
	}
	if channelsChanged {
		current := ""
		if channelIndex >= 0 && channelIndex < len(w.channels) {
			current = w.channels[channelIndex].ID
		}
		w.channels = event.channels
		sendMessage.Call(w.channelList, 0x014B, 0, 0)
		channelIndex = 0
		for index, channel := range w.channels {
			sendMessage.Call(w.channelList, 0x0143, 0, uintptr(wide("#"+channel.Name)))
			if current == channel.ID {
				channelIndex = index
			}
		}
		if len(w.channels) == 0 {
			sendMessage.Call(w.channelList, 0x0143, 0, uintptr(wide("No channels available")))
		}
		sendMessage.Call(w.channelList, 0x014E, uintptr(channelIndex), 0)
	}
	w.populatePilotCharacters(draft, hasDraft)
}

func (w *setupWindow) populatePilotCharacters(preferred string, keepDraft bool) {
	channel := comboSelection(w.channelList)
	available := channel >= 0 && channel < len(w.channels)
	if available && !keepDraft {
		preferred = w.channels[channel].Primary
	}
	sendMessage.Call(w.characterList, 0x014B, 0, 0)
	sendMessage.Call(w.characterList, 0x0143, 0, uintptr(wide("None")))
	selected := 0
	if preferred != "" {
		selected = -1
	}
	for index, character := range w.characterChoices {
		sendMessage.Call(w.characterList, 0x0143, 0, uintptr(wide(character.Name)))
		if character.ID == preferred {
			selected = index + 1
		}
	}
	sendMessage.Call(w.characterList, 0x014E, uintptr(selected), 0)
	w.updatePilotSave()
}

func (w *setupWindow) updatePilotSave() {
	enable := uintptr(0)
	if _, valid := w.currentPilotSelection(); valid && !w.selectionPending && !w.pilotUnavailable {
		enable = 1
	}
	user32.NewProc("EnableWindow").Call(w.link, enable)
}

func (w *setupWindow) updatePilotControls() {
	enabled := uintptr(0)
	if len(w.channels) > 0 && !w.pilotUnavailable {
		enabled = 1
	}
	user32.NewProc("EnableWindow").Call(w.channelList, enabled)
	user32.NewProc("EnableWindow").Call(w.characterList, enabled)
	w.updatePilotSave()
}

func (w *setupWindow) currentPilotSelection() (pilotSelection, bool) {
	channel, character := comboSelection(w.channelList), comboSelection(w.characterList)
	if channel < 0 || channel >= len(w.channels) || character < 0 || character > len(w.characterChoices) {
		return pilotSelection{}, false
	}
	change := pilotSelection{channel: w.channels[channel].ID}
	if character > 0 {
		change.character = w.characterChoices[character-1].ID
	}
	return change, true
}

func (w *setupWindow) savePilotSelection() {
	change, valid := w.currentPilotSelection()
	if w.selectionPending || w.pilotUnavailable || !valid {
		return
	}
	w.selectionPending = true
	user32.NewProc("EnableWindow").Call(w.link, 0)
	setText.Call(w.notice, uintptr(wide("Saving selection…")))
	ctx, generation, token := w.pilotContext, w.pilotGeneration, w.identity.Token
	go func() {
		err := w.pilot.saveSelection(ctx, token, change.channel, change.character)
		w.sendPilotEvent(ctx, pilotWindowEvent{generation: generation, selection: &change, err: err})
	}()
}

func (w *setupWindow) finishPilotSelection(event pilotWindowEvent) {
	w.selectionPending = false
	notice := "Could not save. Check your Discord channel access and try again."
	if event.err == nil {
		for i := range w.channels {
			if w.channels[i].ID == event.selection.channel {
				w.channels[i].Primary = event.selection.character
				notice = "Selection saved for #" + w.channels[i].Name + "."
				break
			}
		}
	}
	w.updatePilotSave()
	setText.Call(w.notice, uintptr(wide(notice)))
}

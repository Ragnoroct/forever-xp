//go:build setupdemo

package main

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	demoTitle          = "Forever XP Setup - Demo"
	demoCode           = "PARTY123"
	browseID           = 100
	linkID             = 101
	installTrackerID   = 103
	firstSaveHelpID    = 120
	aboutHelpID        = 121
	statusRefreshTimer = 1
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	dwmapi   = syscall.NewLazyDLL("dwmapi.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")

	registerClass = user32.NewProc("RegisterClassExW")
	createWindow  = user32.NewProc("CreateWindowExW")
	defaultWindow = user32.NewProc("DefWindowProcW")
	sendMessage   = user32.NewProc("SendMessageW")
	setText       = user32.NewProc("SetWindowTextW")
	getText       = user32.NewProc("GetWindowTextW")
	beginPaint    = user32.NewProc("BeginPaint")
	endPaint      = user32.NewProc("EndPaint")
	fillRect      = user32.NewProc("FillRect")
	drawText      = user32.NewProc("DrawTextW")
	createBrush   = gdi32.NewProc("CreateSolidBrush")
	deleteObject  = gdi32.NewProc("DeleteObject")
	selectObject  = gdi32.NewProc("SelectObject")
	setTextColor  = gdi32.NewProc("SetTextColor")
	setBkColor    = gdi32.NewProc("SetBkColor")
	setBkMode     = gdi32.NewProc("SetBkMode")
	createFont    = gdi32.NewProc("CreateFontW")
	createPen     = gdi32.NewProc("CreatePen")
	roundRect     = gdi32.NewProc("RoundRect")
	setup         *setupWindow
)

const (
	paper    uintptr = 0xF8F6F4
	white    uintptr = 0xFFFFFF
	ink      uintptr = 0x26211B
	muted    uintptr = 0x746254
	border   uintptr = 0xE8E2DE
	accent   uintptr = 0xBC4F50
	onAccent uintptr = 0xFFFFFF
)

type rect struct{ left, top, right, bottom int32 }

type windowClass struct {
	size, style                   uint32
	proc                          uintptr
	classExtra, windowExtra       int32
	instance, icon, cursor, brush uintptr
	menu, name                    *uint16
	smallIcon                     uintptr
}

type message struct {
	hwnd           uintptr
	id             uint32
	wparam, lparam uintptr
	time           uint32
	x, y           int32
	private        uint32
}

type paint struct {
	dc        uintptr
	erase     int32
	dirty     rect
	restore   int32
	incUpdate int32
	reserved  [32]byte
}

type drawItem struct {
	controlType, id, item, action, state uint32
	hwnd, dc                             uintptr
	bounds                               rect
	data                                 uintptr
}

type textStyle struct {
	foreground, background uintptr
}

type setupWindow struct {
	window, instance                                uintptr
	titleFont, headingFont, bodyFont                uintptr
	backgroundBrush, cardBrush                      uintptr
	path, instructions, codeLabel, code, link       uintptr
	addonStatus, installTracker, syncStatus, notice uintptr
	styles                                          map[uintptr]textStyle
	root                                            string
	dpi                                             int32
	linked                                          bool
	pilot                                           *pilotClient
	pilotInbox                                      chan pilotWindowEvent
	pilotGeneration                                 uint64
	pilotStop                                       func()
	identity                                        pilotIdentity
	pilotContext                                    context.Context
	channelList, characterList                      uintptr
	channelLabel, characterLabel                    uintptr
	channels                                        []pilotChannel
	characterChoices                                []pilotChoice
	selectionPending                                bool
	pilotUnavailable                                bool
}

func setupTitle() string {
	if setupServer != "" {
		return "Forever XP Setup - Local Pilot"
	}
	return demoTitle
}

func wide(value string) unsafe.Pointer {
	return unsafe.Pointer(syscall.StringToUTF16Ptr(value))
}

func main() {
	runtime.LockOSThread()
	initCOM := ole32.NewProc("CoInitializeEx")
	result, _, _ := initCOM.Call(0, 0x6) // STA and no legacy OLE window.
	if int32(result) >= 0 {
		defer ole32.NewProc("CoUninitialize").Call()
	}
	user32.NewProc("SetProcessDPIAware").Call()
	if err := runSetup(); err != nil {
		user32.NewProc("MessageBoxW").Call(0, uintptr(wide(err.Error())), uintptr(wide(setupTitle())), 0x10)
	}
}

func runSetup() error {
	var work rect
	user32.NewProc("SystemParametersInfoW").Call(0x30, 0, uintptr(unsafe.Pointer(&work)), 0)
	instance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	dpi, _, _ := user32.NewProc("GetDpiForSystem").Call()
	setup = &setupWindow{instance: instance, dpi: int32(dpi), styles: make(map[uintptr]textStyle)}
	if setupServer != "" {
		client, err := newPilotClient(setupServer)
		if err != nil {
			return err
		}
		setup.pilot, setup.pilotInbox = &client, make(chan pilotWindowEvent, 8)
	}
	if setup.dpi < 96 {
		setup.dpi = 96
	}
	setup.backgroundBrush, _, _ = createBrush.Call(paper)
	setup.cardBrush, _, _ = createBrush.Call(white)
	setup.titleFont = setup.font(32, 700)
	setup.headingFont = setup.font(17, 600)
	setup.bodyFont = setup.font(15, 400)
	defer func() {
		for _, handle := range []uintptr{setup.titleFont, setup.headingFont, setup.bodyFont, setup.backgroundBrush, setup.cardBrush} {
			deleteObject.Call(handle)
		}
	}()
	setup.root = setupWoWRoot()
	className := syscall.StringToUTF16Ptr("ForeverXPSetupDemo")
	cursor, _, _ := user32.NewProc("LoadCursorW").Call(0, 32512)
	class := windowClass{instance: instance, name: className, cursor: cursor}
	class.size = uint32(unsafe.Sizeof(class))
	class.proc = syscall.NewCallback(setupProc)
	if result, _, err := registerClass.Call(uintptr(unsafe.Pointer(&class))); result == 0 {
		return fmt.Errorf("open Forever XP setup: %w", err)
	}
	menu, err := setupHelpMenu()
	if err != nil {
		return err
	}
	const style = 0x00CA0000 // Caption, system menu, minimize button.
	bounds := rect{right: setup.scale(536), bottom: setup.scale(372)}
	user32.NewProc("AdjustWindowRectEx").Call(uintptr(unsafe.Pointer(&bounds)), style, 1, 0)
	width, height := bounds.right-bounds.left, bounds.bottom-bounds.top
	x := work.left + (work.right-work.left-width)/2
	y := work.top + (work.bottom-work.top-height)/2
	hwnd, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(className)), uintptr(wide(setupTitle())), style,
		uintptr(x), uintptr(y), uintptr(width), uintptr(height), 0, menu, instance, 0)
	runtime.KeepAlive(className)
	if hwnd == 0 {
		user32.NewProc("DestroyMenu").Call(menu)
		return fmt.Errorf("open Forever XP setup: %w", err)
	}
	setup.window = hwnd
	setup.controls()
	if setup.pilot != nil {
		setup.restorePilot()
	}
	setup.caption()
	user32.NewProc("SetTimer").Call(hwnd, statusRefreshTimer, 5000, 0)
	user32.NewProc("ShowWindow").Call(hwnd, 5)
	user32.NewProc("UpdateWindow").Call(hwnd)
	var msg message
	getMessage := user32.NewProc("GetMessageW")
	dialogMessage := user32.NewProc("IsDialogMessageW")
	translate := user32.NewProc("TranslateMessage")
	dispatch := user32.NewProc("DispatchMessageW")
	for {
		result, _, err := getMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		switch int32(result) {
		case 0:
			return nil
		case -1:
			return fmt.Errorf("read setup window messages: %w", err)
		}
		if msg.id == 0x0100 && msg.hwnd == setup.code && msg.wparam == 13 {
			setup.pair()
			continue
		}
		if handled, _, _ := dialogMessage.Call(hwnd, uintptr(unsafe.Pointer(&msg))); handled == 0 {
			translate.Call(uintptr(unsafe.Pointer(&msg)))
			dispatch.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
}

func setupHelpMenu() (uintptr, error) {
	menu, _, err := user32.NewProc("CreateMenu").Call()
	if menu == 0 {
		return 0, fmt.Errorf("create setup menu: %w", err)
	}
	destroyMenu := user32.NewProc("DestroyMenu")
	help, _, err := user32.NewProc("CreatePopupMenu").Call()
	if help == 0 {
		destroyMenu.Call(menu)
		return 0, fmt.Errorf("create Help menu: %w", err)
	}
	appendItem := user32.NewProc("AppendMenuW")
	result, _, err := appendItem.Call(help, 0, firstSaveHelpID, uintptr(wide("&Finding your characters")))
	if result != 0 {
		result, _, err = appendItem.Call(help, 0, aboutHelpID, uintptr(wide("&About Forever XP")))
	}
	if result != 0 {
		result, _, err = appendItem.Call(menu, 0x10, help, uintptr(wide("&Help"))) // MF_POPUP
	}
	if result == 0 {
		destroyMenu.Call(help)
		destroyMenu.Call(menu)
		return 0, fmt.Errorf("populate Help menu: %w", err)
	}
	return menu, nil
}

func (w *setupWindow) scale(value int32) int32 { return (value*w.dpi + 48) / 96 }

func (w *setupWindow) font(size, weight int32) uintptr {
	font, _, _ := createFont.Call(uintptr(-w.scale(size)), 0, 0, 0, uintptr(weight),
		0, 0, 0, 1, 0, 0, 5, 0, uintptr(wide("Segoe UI")))
	return font
}

func (w *setupWindow) control(class, text string, id, style uintptr, x, y, width, height int32, font uintptr) uintptr {
	handle, _, _ := createWindow.Call(0, uintptr(wide(class)), uintptr(wide(text)), 0x50000000|style,
		uintptr(w.scale(x)), uintptr(w.scale(y)), uintptr(w.scale(width)), uintptr(w.scale(height)),
		w.window, id, w.instance, 0)
	sendMessage.Call(handle, 0x0030, font, 1)
	return handle
}

func (w *setupWindow) label(text string, x, y, width, height int32, font, foreground, background uintptr) uintptr {
	handle := w.control("Static", text, 0, 0x00004080, x, y, width, height, font)
	w.styles[handle] = textStyle{foreground: foreground, background: background}
	return handle
}

func (w *setupWindow) controls() {
	w.label("Forever XP", 32, 15, 346, 43, w.titleFont, ink, paper)

	w.label("WoW Forever", 49, 83, 300, 24, w.headingFont, ink, white)
	w.control("Button", "WoW &folder…", browseID, 0x1000B, 365, 80, 122, 30, w.bodyFont)
	w.path = w.label("", 49, 109, 300, 22, w.bodyFont, muted, white)
	w.addonStatus = w.label("", 49, 137, 300, 22, w.bodyFont, ink, white)
	w.installTracker = w.control("Button", "", installTrackerID, 0x1000B, 353, 131, 134, 32, w.bodyFont)

	w.label("Discord", 49, 199, 435, 24, w.headingFont, ink, white)
	w.instructions = w.label("Use Link PC on your Discord board to get a code.", 49, 226, 438, 22, w.bodyFont, muted, white)
	w.codeLabel = w.label("One-time code", 49, 245, 316, 18, w.bodyFont, muted, white)
	w.code = w.control("Edit", "", 102, 0x10080, 61, 273, 292, 23, w.bodyFont)
	w.styles[w.code] = textStyle{foreground: ink, background: white}
	sendMessage.Call(w.code, 0x1501, 1, uintptr(wide("Paste one-time code")))
	sendMessage.Call(w.code, 0x00C5, 18, 0)
	if w.pilot != nil {
		w.channelLabel = w.label("Channel", 49, 249, 142, 20, w.bodyFont, muted, white)
		w.channelList = w.control("ComboBox", "", pilotChannelID, 0x210003, 49, 270, 140, 190, w.bodyFont)
		w.characterLabel = w.label("Character", 201, 249, 164, 20, w.bodyFont, muted, white)
		w.characterList = w.control("ComboBox", "", pilotCharacterID, 0x210003, 201, 270, 164, 190, w.bodyFont)
		sendMessage.Call(w.channelList, 0x0160, uintptr(w.scale(200)), 0)   // CB_SETDROPPEDWIDTH
		sendMessage.Call(w.characterList, 0x0160, uintptr(w.scale(300)), 0) // CB_SETDROPPEDWIDTH
		w.showTrackingControls(false)
	}
	w.link = w.control("Button", "&Link PC", linkID, 0x1000B, 375, 263, 112, 36, w.bodyFont)
	w.notice = w.label(w.defaultNotice(), 49, 305, 438, 21, w.bodyFont, muted, white)
	w.syncStatus = w.label("", 33, 347, 470, 21, w.bodyFont, muted, paper)
	w.refreshStatus()
}

func (w *setupWindow) caption() {
	setAttribute := dwmapi.NewProc("DwmSetWindowAttribute")
	captionColor, captionText, corner := uint32(0xE9DED4), uint32(ink), uint32(2)
	setAttribute.Call(w.window, 35, uintptr(unsafe.Pointer(&captionColor)), 4)
	setAttribute.Call(w.window, 36, uintptr(unsafe.Pointer(&captionText)), 4)
	setAttribute.Call(w.window, 33, uintptr(unsafe.Pointer(&corner)), 4)
}

func (w *setupWindow) refreshAddonStatus() setupTrackerStatus {
	status := setupAddonStatus(w.root)
	setText.Call(w.addonStatus, uintptr(wide(status.label)))
	setText.Call(w.installTracker, uintptr(wide(status.action)))
	var show uintptr
	if status.action != "" {
		show = 5
	}
	user32.NewProc("ShowWindow").Call(w.installTracker, show)
	return status
}

func (w *setupWindow) refreshStatus() {
	tracker := w.refreshAddonStatus()
	path, status := w.root, ""
	if w.root == "" {
		path = "WoW Forever folder needed"
	} else if saved, err := latestSnapshot(w.root, ""); err == nil {
		if w.pilot == nil {
			status = fmt.Sprintf("Latest local save · %s · Level %d", saved.character, saved.level)
		}
	} else if tracker.label == "Tracker installed" {
		status = "Log in to WoW and type /reload to save your character."
	}
	setText.Call(w.path, uintptr(wide(path)))
	setText.Call(w.syncStatus, uintptr(wide(status)))
}

func (w *setupWindow) pair() {
	if enabled, _, _ := user32.NewProc("IsWindowEnabled").Call(w.link); enabled == 0 {
		return
	}
	if w.pilot != nil {
		w.pairPilot()
		return
	}
	if w.linked {
		w.linked = false
		setText.Call(w.instructions, uintptr(wide("Use Link PC on your Discord board to get a code.")))
		setText.Call(w.code, uintptr(wide("")))
		sendMessage.Call(w.code, 0x1501, 1, uintptr(wide("Paste one-time code")))
		setText.Call(w.link, uintptr(wide("&Link PC")))
		user32.NewProc("EnableWindow").Call(w.code, 1)
		setText.Call(w.notice, uintptr(wide("Demo · Use PARTY123 to try linking.")))
		return
	}
	var code [20]uint16
	getText.Call(w.code, uintptr(unsafe.Pointer(&code[0])), uintptr(len(code)))
	if !strings.EqualFold(strings.TrimSpace(syscall.UTF16ToString(code[:])), demoCode) {
		setText.Call(w.notice, uintptr(wide("Use PARTY123 to try the demo.")))
		user32.NewProc("SetFocus").Call(w.code)
		return
	}
	w.linked = true
	setText.Call(w.instructions, uintptr(wide("Linked to Demo account")))
	setText.Call(w.code, uintptr(wide("")))
	sendMessage.Call(w.code, 0x1501, 0, uintptr(wide("This PC is linked")))
	user32.NewProc("EnableWindow").Call(w.code, 0)
	setText.Call(w.link, uintptr(wide("&Reconnect")))
	setText.Call(w.notice, uintptr(wide("Demo · Pairing is simulated.")))
}

func (w *setupWindow) browse() {
	path, err := chooseWoWFolder(w.window)
	if err != nil {
		setText.Call(w.notice, uintptr(wide("The folder picker could not open.")))
		return
	}
	if path == "" {
		return
	}
	root := foreverRoot(path)
	if root == "" {
		setText.Call(w.notice, uintptr(wide("Choose a folder containing WoW Forever.")))
		return
	}
	w.root = root
	w.refreshStatus()
	setText.Call(w.notice, uintptr(wide(w.defaultNotice())))
	if err := rememberSetupWoWRoot(root); err != nil {
		setText.Call(w.notice, uintptr(wide("WoW folder selected for this session.")))
	}
	if w.pilot != nil && w.linked {
		w.startPilotSync()
	}
}

func (w *setupWindow) defaultNotice() string {
	if w.pilot != nil {
		return ""
	}
	if w.linked {
		return "Demo · Pairing is simulated."
	}
	return "Demo · Use PARTY123 to try linking."
}

func (w *setupWindow) installWoWTracker() {
	if setupAddonStatus(w.root).action == "" {
		return
	}
	message, err := installForCurrentSession(w.root)
	if err != nil {
		user32.NewProc("MessageBoxW").Call(w.window, uintptr(wide(err.Error())), uintptr(wide("Tracker installation")), 0x30)
		return
	}
	w.refreshAddonStatus()
	if !strings.Contains(message, "/reload") {
		message += " Log in to WoW and type /reload to save your character."
	}
	user32.NewProc("MessageBoxW").Call(w.window, uintptr(wide(message)), uintptr(wide("Tracker installed")), 0x40)
}

func setupProc(hwnd uintptr, msg uint32, wparam, lparam uintptr) uintptr {
	switch msg {
	case 0x0002: // WM_DESTROY
		user32.NewProc("KillTimer").Call(hwnd, statusRefreshTimer)
		if setup.pilotStop != nil {
			setup.pilotStop()
		}
		user32.NewProc("PostQuitMessage").Call(0)
		return 0
	case pilotResultMessage:
		select {
		case event := <-setup.pilotInbox:
			setup.applyPilotEvent(event)
		default:
		}
		return 0
	case 0x000F: // WM_PAINT
		setup.paint(hwnd)
		return 0
	case 0x0113: // WM_TIMER
		if wparam == statusRefreshTimer {
			if setup.pilot == nil || !setup.linked {
				setup.refreshStatus()
			} else {
				setup.refreshAddonStatus()
			}
			return 0
		}
	case 0x0111: // WM_COMMAND
		if setup.linked && setup.pilot != nil && wparam>>16 == 1 {
			switch uint16(wparam) {
			case pilotChannelID:
				setup.populatePilotCharacters("", false)
			case pilotCharacterID:
				setup.updatePilotSave()
			}
		}
		if wparam>>16 == 0 {
			switch uint16(wparam) {
			case browseID:
				setup.browse()
			case installTrackerID:
				setup.installWoWTracker()
			case linkID:
				setup.pair()
			case firstSaveHelpID:
				const instructions = "Enable Forever XP Tracker in WoW’s AddOns list. Log into the character and type /reload in chat to save its name and ruleset. If you just updated the addon while playing, the first /reload loads it and the second saves the ruleset."
				user32.NewProc("MessageBoxW").Call(hwnd, uintptr(wide(instructions)), uintptr(wide("Finding your characters")), 0x40)
			case aboutHelpID:
				message := "Windows client " + setupVersion
				if detail := setupAddonStatus(setup.root).detail; detail != "" {
					message += "\n" + detail
				}
				user32.NewProc("MessageBoxW").Call(hwnd, uintptr(wide(message)), uintptr(wide("About Forever XP")), 0x40)
			}
		}
	case 0x002B: // WM_DRAWITEM
		var item drawItem
		kernel32.NewProc("RtlMoveMemory").Call(uintptr(unsafe.Pointer(&item)), lparam, unsafe.Sizeof(item))
		setup.drawButton(&item)
		return 1
	case 0x0133, 0x0138: // WM_CTLCOLOREDIT and WM_CTLCOLORSTATIC
		if style, ok := setup.styles[lparam]; ok {
			setTextColor.Call(wparam, style.foreground)
			setBkColor.Call(wparam, style.background)
			if style.background == paper {
				return setup.backgroundBrush
			}
			return setup.cardBrush
		}
	}
	result, _, _ := defaultWindow.Call(hwnd, uintptr(msg), wparam, lparam)
	return result
}

func (w *setupWindow) paint(hwnd uintptr) {
	var drawing paint
	dc, _, _ := beginPaint.Call(hwnd, uintptr(unsafe.Pointer(&drawing)))
	fillRect.Call(dc, uintptr(unsafe.Pointer(&drawing.dirty)), w.backgroundBrush)
	for _, card := range []rect{{32, 70, 504, 175}, {32, 186, 504, 335}} {
		w.rounded(dc, rect{w.scale(card.left), w.scale(card.top), w.scale(card.right), w.scale(card.bottom)}, white, border)
	}
	if w.pilot == nil || !w.linked {
		w.rounded(dc, rect{w.scale(49), w.scale(263), w.scale(365), w.scale(299)}, white, border)
	}
	endPaint.Call(hwnd, uintptr(unsafe.Pointer(&drawing)))
}

func (w *setupWindow) rounded(dc uintptr, bounds rect, fill, stroke uintptr) {
	brush, _, _ := createBrush.Call(fill)
	pen, _, _ := createPen.Call(0, 1, stroke)
	oldBrush, _, _ := selectObject.Call(dc, brush)
	oldPen, _, _ := selectObject.Call(dc, pen)
	radius := uintptr(w.scale(13))
	roundRect.Call(dc, uintptr(bounds.left), uintptr(bounds.top), uintptr(bounds.right), uintptr(bounds.bottom), radius, radius)
	selectObject.Call(dc, oldBrush)
	selectObject.Call(dc, oldPen)
	deleteObject.Call(brush)
	deleteObject.Call(pen)
}

func (w *setupWindow) drawButton(item *drawItem) {
	fill, stroke, text := white, border, ink
	if item.id == linkID || item.id == installTrackerID {
		fill, stroke, text = accent, accent, onAccent
	}
	if item.state&1 != 0 {
		if item.id == linkID || item.id == installTrackerID {
			fill, stroke = 0xA93E3F, 0xA93E3F
		} else {
			fill = paper
		}
	}
	if item.state&0x4 != 0 { // ODS_DISABLED
		fill, stroke, text = paper, border, muted
	}
	fillRect.Call(item.dc, uintptr(unsafe.Pointer(&item.bounds)), w.cardBrush)
	w.rounded(item.dc, item.bounds, fill, stroke)
	oldFont, _, _ := selectObject.Call(item.dc, w.bodyFont)
	setBkMode.Call(item.dc, 1)
	setTextColor.Call(item.dc, text)
	var label [32]uint16
	count, _, _ := getText.Call(item.hwnd, uintptr(unsafe.Pointer(&label[0])), uintptr(len(label)))
	drawText.Call(item.dc, uintptr(unsafe.Pointer(&label[0])), count, uintptr(unsafe.Pointer(&item.bounds)), 0x125)
	if item.state&0x10 != 0 {
		focus := item.bounds
		margin := w.scale(4)
		focus.left += margin
		focus.top += margin
		focus.right -= margin
		focus.bottom -= margin
		user32.NewProc("DrawFocusRect").Call(item.dc, uintptr(unsafe.Pointer(&focus)))
	}
	selectObject.Call(item.dc, oldFont)
}

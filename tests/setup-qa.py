import argparse
from contextlib import closing, contextmanager
import ctypes as c
from ctypes import wintypes as w
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import json
import msvcrt
import os
import re
import sqlite3
import struct
import subprocess
import tempfile
import threading
import time
from uuid import uuid4
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import ProxyHandler, Request, build_opener
import zlib


BROWSE, INSTALL, CODE, ADD, CHANNEL, CHARACTER = 100, 103, 102, 170, 110, 111
NOTICE, DOCTOR, HEADING = 114, 122, 123
STARTUP, BACKGROUND, AUTO_UPDATE, QUIT, TRAY_ICON, BACKGROUND_WARNING = 125, 126, 127, 128, 135, 171
REPORT, ACCOUNT, LINK = 152, 156, 157
STATUS_GROUP, BOARD_GROUP, CHARACTER_GROUP, BOARD_SCROLL, CHARACTER_HINT = 163, 164, 165, 166, 169
BOARD_ROWS = (200, 204, 208)
CHARACTER_ROWS = (240, 245, 250)
DOCTOR_TITLE = "Forever XP Doctor"
TOKEN = "A" * 43
LINK_CODE = "ABCDEFGHIJKLMNOP"
SECOND_LINK_CODE = "QRSTUVWXYZABCDEF"
EXTRA_BOARDS = {str(board): f"fixture-{board}" for board in range(22, 29)}
BOARDS = {"20": "forever-party", "21": "weekend-party"} | EXTRA_BOARDS
LEAF = "Test Leaf"
SPARE = "Spare Sprout"
RESERVE = "Reserve Stem"
ADDON = Path(__file__).resolve().parents[1] / "addon" / "ForeverXPTracker"
BUNDLE_VERSION = next(line.removeprefix("## Version: ")
                      for line in (ADDON / "ForeverXPTracker.toc").read_text(encoding="utf-8").splitlines()
                      if line.startswith("## Version: "))
TITLE = f"Forever XP Setup {BUNDLE_VERSION} (Test)"
FXP3_SUFFIX = f"|PVE|{BUNDLE_VERSION}|PLAYER_ENTERING_WORLD"
FEED_PAUSE_SECONDS = 0.55


class API(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def reply(self, status, body=None):
        payload = b"" if body is None else json.dumps(body).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        if not self.server.state["misrouted"] and not self.server.state["legacy"]:
            self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(payload)

    def read_body(self):
        if self.headers.get("Transfer-Encoding", "").lower() == "chunked":
            chunks = []
            while size := int(self.rfile.readline().split(b";")[0], 16):
                chunks.append(self.rfile.read(size))
                assert self.rfile.read(2) == b"\r\n"
            assert self.rfile.readline() == b"\r\n"
            return json.loads(b"".join(chunks))
        return json.loads(self.rfile.read(int(self.headers["Content-Length"])))

    def authorized(self):
        assert self.headers["Authorization"] == "Bearer " + TOKEN
        if self.server.state["offline"]:
            self.reply(503)
            return False
        return True

    def do_POST(self):
        assert self.path == "/api/v1/channel-links"
        code = self.read_body().get("code")
        state = self.server.state
        board = {LINK_CODE: "20", SECOND_LINK_CODE: "21"}.get(code)
        if board is None or code in state["codes_used"]:
            self.reply(404)
            return
        if state["linked"] and not self.authorized():
            return
        state["pairs"] += 1
        state["codes_used"].add(code)
        state["linked"].add(board)
        self.reply(200, {"device_token": TOKEN, "discord_username": "Test Player", "channel_id": board})

    def do_GET(self):
        state = self.server.state
        if state["misrouted"]:
            self.reply(404)
            return
        if self.path == "/api/v1/status":
            if hold := self.server.status_hold:
                started, release = hold
                started.set()
                assert release.wait(4), "test did not release the held status response"
            if state["offline"]:
                self.reply(503)
            elif state["legacy"] or (state["protected_status"] and
                    (not state["linked"] or self.headers.get("Authorization") != "Bearer " + TOKEN)):
                self.reply(404)
            else:
                status = {"service": "forever-xp", "server_version": "0.2.0", "api_version": state["api_version"],
                          "channel_linking": state["channel_linking"]}
                if state["character_replacement"]:
                    status.update(server_version="0.2.4", character_replacement=True)
                self.reply(200, status)
            return
        if self.path == "/api/v1/channels" and not self.headers.get("Authorization"):
            payload = b"Link this PC first\n"
            self.send_response(401)
            self.send_header("Content-Type", "text/plain; charset=utf-8")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
            return
        if not self.authorized():
            return
        available = state["linked"] - state["unavailable_boards"]
        if self.path == "/api/v1/channel-links":
            self.reply(200, [{"channel_id": board, "name": BOARDS[board] if board in available else "Unavailable board",
                              "available": board in available} for board in sorted(state["linked"])])
            return
        if self.path == "/api/v1/channels":
            self.reply(200, [{"channel_id": board, "name": BOARDS[board]} for board in sorted(available)])
            return
        assert self.path == "/api/v1/characters"
        if state["character_reads_unavailable"]:
            self.reply(503)
            return
        state["scans"] += 1
        if state["lost_replacement"] is not None:
            state["drop_replacement_reply"] = False
        characters = []
        for char, key in state["keys"].items():
            channel = state["assignments"].get(char)
            characters.append({"character_id": char, "game_key": key, "tracking": channel in available,
                               "channel_id": channel if channel in available else None})
        self.reply(200, characters)

    def do_DELETE(self):
        if not self.authorized():
            return
        assert self.path.startswith("/api/v1/channel-links/")
        board = self.path.removeprefix("/api/v1/channel-links/")
        assert board in BOARDS
        self.server.state["linked"].discard(board)
        self.reply(204)

    def do_PUT(self):
        body = self.read_body()
        if not self.authorized():
            return
        state = self.server.state
        if self.path == "/api/v1/characters":
            by_name = {item["display_name"]: item["game_key"] for item in body}
            assert set(by_name) in ({LEAF, SPARE}, {LEAF, SPARE, RESERVE})
            assert all(len(key) == 64 for key in by_name.values())
            state["keys"] = {"leaf": by_name[LEAF], "spare": by_name[SPARE]}
            if RESERVE in by_name:
                state["keys"]["reserve"] = by_name[RESERVE]
        elif self.path.endswith("/channel"):
            state["assignment_requests"] += 1
            char = self.path.removeprefix("/api/v1/characters/").removesuffix("/channel")
            assert char in state["keys"]
            channel = body["channel_id"]
            assert channel is None or channel in state["linked"] - state["unavailable_boards"]
            replacement = body.get("replace_with_character_id")
            if replacement is not None:
                assert state["character_replacement"] and replacement in state["keys"] and replacement != char
                expected = body["expected_channel_id"]
                already_applied = char not in state["assignments"] and state["assignments"].get(replacement) == channel
                if not already_applied:
                    if state["assignments"].get(char) != expected or replacement in state["assignments"]:
                        self.reply(409)
                        return
                    state["assignments"].pop(char)
                    state["assignments"][replacement] = channel
                if state["drop_replacement_reply"]:
                    state["lost_replacement"] = (char, replacement)
                    self.close_connection = True
                    return
            elif channel is None:
                state["assignments"].pop(char, None)
            else:
                state["assignments"][char] = channel
        else:
            char = self.path.removeprefix("/api/v1/characters/").removesuffix("/snapshot")
            assert state["assignments"].get(char) in state["linked"] - state["unavailable_boards"]
            assert self.path == f"/api/v1/characters/{char}/snapshot"
            state["uploads"].append(body)
            state["uploaded_ids"].append(char)
        self.reply(204)


class FixtureServer(ThreadingHTTPServer):
    def __init__(self):
        super().__init__(("127.0.0.1", 0), API)
        self.state = {"offline": False, "legacy": False, "api_version": 1, "channel_linking": True,
                      "character_replacement": True, "protected_status": True, "misrouted": False,
                      "drop_replacement_reply": False, "lost_replacement": None, "character_reads_unavailable": False,
                      "pairs": 0, "codes_used": set(), "linked": set(), "assignments": {}, "assignment_requests": 0,
                      "keys": {}, "scans": 0, "uploads": [], "uploaded_ids": [], "unavailable_boards": set()}
        self.status_hold = None
        self.error = threading.Event()

    def handle_error(self, request, address):
        self.error.set()
        super().handle_error(request, address)


user = c.WinDLL("user32", use_last_error=True)
kernel = c.WinDLL("kernel32", use_last_error=True)
gdi = c.WinDLL("gdi32", use_last_error=True)
user.FindWindowExW.argtypes = (w.HWND, w.HWND, w.LPCWSTR, w.LPCWSTR)
user.FindWindowExW.restype = w.HWND
user.GetWindowThreadProcessId.argtypes = (w.HWND, c.POINTER(w.DWORD))
user.GetDlgItem.argtypes = (w.HWND, c.c_int)
user.GetDlgItem.restype = w.HWND
WinEventProc = c.WINFUNCTYPE(None, w.HANDLE, w.DWORD, w.HWND, w.LONG, w.LONG, w.DWORD, w.DWORD)
user.SetWinEventHook.argtypes = (w.DWORD, w.DWORD, w.HMODULE, WinEventProc, w.DWORD, w.DWORD, w.DWORD)
user.SetWinEventHook.restype = w.HANDLE
user.UnhookWinEvent.argtypes = (w.HANDLE,)
user.PeekMessageW.argtypes = (c.POINTER(w.MSG), w.HWND, w.UINT, w.UINT, w.UINT)
user.GetMenu.argtypes = (w.HWND,)
user.GetMenu.restype = w.HMENU
user.IsWindowVisible.argtypes = user.IsWindowEnabled.argtypes = (w.HWND,)
user.SendMessageW.argtypes = user.PostMessageW.argtypes = (w.HWND, w.UINT, w.WPARAM, w.LPARAM)
user.SendMessageW.restype = c.c_ssize_t
user.CreateDesktopW.argtypes = (w.LPCWSTR, w.LPCWSTR, w.LPVOID, w.DWORD, w.DWORD, w.LPVOID)
user.CreateDesktopW.restype = w.HANDLE
user.GetProcessWindowStation.restype = w.HANDLE
user.GetThreadDesktop.argtypes = (w.DWORD,)
user.GetThreadDesktop.restype = w.HANDLE
user.OpenInputDesktop.argtypes = (w.DWORD, w.BOOL, w.DWORD)
user.OpenInputDesktop.restype = w.HANDLE
user.SetThreadDesktop.argtypes = user.CloseDesktop.argtypes = (w.HANDLE,)
user.GetUserObjectInformationW.argtypes = (w.HANDLE, c.c_int, w.LPVOID, w.DWORD, c.POINTER(w.DWORD))
kernel.GetCurrentThreadId.restype = w.DWORD
kernel.CloseHandle.argtypes = (w.HANDLE,)
kernel.TerminateProcess.argtypes = (w.HANDLE, w.UINT)
kernel.WaitForSingleObject.argtypes = (w.HANDLE, w.DWORD)
kernel.WaitForSingleObject.restype = w.DWORD
kernel.GetExitCodeProcess.argtypes = (w.HANDLE, c.POINTER(w.DWORD))
user.GetWindowRect.argtypes = (w.HWND, c.POINTER(w.RECT))
user.PrintWindow.argtypes = (w.HWND, w.HDC, w.UINT)
user.GetDpiForWindow.argtypes = (w.HWND,)
user.GetDpiForWindow.restype = w.UINT
user.SetThreadDpiAwarenessContext.argtypes = (w.HANDLE,)
user.SetThreadDpiAwarenessContext.restype = w.HANDLE
gdi.CreateCompatibleDC.argtypes = (w.HDC,)
gdi.CreateCompatibleDC.restype = w.HDC
gdi.CreateDIBSection.argtypes = (w.HDC, w.LPVOID, w.UINT, c.POINTER(w.LPVOID), w.HANDLE, w.DWORD)
gdi.CreateDIBSection.restype = w.HANDLE
gdi.SelectObject.argtypes = (w.HDC, w.HANDLE)
gdi.SelectObject.restype = w.HANDLE
gdi.DeleteDC.argtypes = (w.HDC,)
gdi.DeleteObject.argtypes = (w.HANDLE,)


class StartupInfo(c.Structure):
    _fields_ = [
        ("cb", w.DWORD), ("reserved", w.LPWSTR), ("desktop", w.LPWSTR), ("title", w.LPWSTR),
        ("x", w.DWORD), ("y", w.DWORD), ("width", w.DWORD), ("height", w.DWORD),
        ("chars_x", w.DWORD), ("chars_y", w.DWORD), ("fill", w.DWORD), ("flags", w.DWORD),
        ("show", w.WORD), ("reserved_length", w.WORD), ("reserved_data", w.LPVOID),
        ("stdin", w.HANDLE), ("stdout", w.HANDLE), ("stderr", w.HANDLE),
    ]


class ProcessInfo(c.Structure):
    _fields_ = [("process", w.HANDLE), ("thread", w.HANDLE), ("pid", w.DWORD), ("tid", w.DWORD)]


kernel.CreateProcessW.argtypes = (w.LPCWSTR, w.LPWSTR, w.LPVOID, w.LPVOID, w.BOOL, w.DWORD,
                                 w.LPVOID, w.LPCWSTR, c.POINTER(StartupInfo), c.POINTER(ProcessInfo))


def check_win32(result):
    if not result:
        raise c.WinError(c.get_last_error())
    return result


def desktop_object_name(handle):
    name = c.create_unicode_buffer(256)
    length = w.DWORD()
    check_win32(user.GetUserObjectInformationW(handle, 2, name, c.sizeof(name), c.byref(length)))
    return name.value


@contextmanager
def private_desktop():
    thread = kernel.GetCurrentThreadId()
    original = check_win32(user.GetThreadDesktop(thread))
    station = desktop_object_name(check_win32(user.GetProcessWindowStation()))
    name = f"ForeverXP-Test-{uuid4().hex}"
    rights = 0x0001 | 0x0002 | 0x0004 | 0x0040 | 0x0080  # Read objects, create windows/menus, enumerate, write objects.
    desktop = check_win32(user.CreateDesktopW(name, None, None, 0, rights, None))
    def check_not_input_desktop():
        input_desktop = check_win32(user.OpenInputDesktop(0, False, 0x0001))
        try:
            assert desktop_object_name(input_desktop) != name
        finally:
            check_win32(user.CloseDesktop(input_desktop))
    try:
        check_win32(user.SetThreadDesktop(desktop))
        assert desktop_object_name(user.GetThreadDesktop(thread)) == name
        check_not_input_desktop()
        try:
            yield f"{station}\\{name}"
        finally:
            check_not_input_desktop()
    finally:
        check_win32(user.SetThreadDesktop(original))
        check_win32(user.CloseDesktop(desktop))


class DesktopProcess:
    def __init__(self, exe, origin, env, desktop, startup=False):
        args = [str(exe)]
        if startup:
            args.append("--startup")
        if origin is not None:
            args.extend(("--server", origin))
        command = c.create_unicode_buffer(subprocess.list2cmdline(args))
        environment = c.create_unicode_buffer("\x00".join(f"{key}={env[key]}" for key in sorted(env, key=str.upper)) + "\x00")
        startup = StartupInfo(cb=c.sizeof(StartupInfo), desktop=desktop, flags=0x80)
        info = ProcessInfo()
        check_win32(kernel.CreateProcessW(str(exe), command, None, None, False, 0x400 | subprocess.CREATE_NO_WINDOW,
                                         environment, str(exe.parent), c.byref(startup), c.byref(info)))
        self.pid, self.handle = info.pid, info.process
        check_win32(kernel.CloseHandle(info.thread))

    def wait(self, timeout=None):
        result = kernel.WaitForSingleObject(self.handle, 0xffffffff if timeout is None else int(timeout * 1000))
        if result == 0x102:
            raise subprocess.TimeoutExpired("Forever XP Setup", timeout)
        if result != 0:
            raise c.WinError(c.get_last_error())
        code = w.DWORD()
        check_win32(kernel.GetExitCodeProcess(self.handle, c.byref(code)))
        check_win32(kernel.CloseHandle(self.handle))
        return code.value

    def terminate(self):
        if kernel.WaitForSingleObject(self.handle, 0) != 0:
            check_win32(kernel.TerminateProcess(self.handle, 1))


def capture_private_frame(hwnd, process, redact_picker=False):
    assert window_is_owned(hwnd, process)
    previous = check_win32(user.SetThreadDpiAwarenessContext(w.HANDLE(-4)))  # Per-monitor DPI-aware v2.
    try:
        return render_private_frame(hwnd, process, redact_picker)
    finally:
        check_win32(user.SetThreadDpiAwarenessContext(previous))


def render_private_frame(hwnd, process, redact_picker):
    bounds = w.RECT()
    check_win32(user.GetWindowRect(hwnd, c.byref(bounds)))
    width, height = bounds.right - bounds.left, bounds.bottom - bounds.top
    assert 0 < width <= 4096 and 0 < height <= 4096
    pixels = w.LPVOID()
    info = c.create_string_buffer(struct.pack("<IiiHHIIiiII", 40, width, -height, 1, 32, 0, 0, 0, 0, 0, 0))
    dc = check_win32(gdi.CreateCompatibleDC(None))
    bitmap = None
    previous = None
    try:
        bitmap = check_win32(gdi.CreateDIBSection(dc, info, 0, c.byref(pixels), None, 0))
        c.memset(pixels, 0xA5, width * height * 4)
        previous = check_win32(gdi.SelectObject(dc, bitmap))
        timeout = threading.Timer(8.0, process.terminate)
        timeout.daemon = True
        timeout.start()
        try:
            rendered = user.PrintWindow(hwnd, dc, 0)
        finally:
            timeout.cancel()
            timeout.join()
        gdi.GdiFlush()
        raw = c.string_at(pixels, width * height * 4)
    finally:
        if previous:
            gdi.SelectObject(dc, previous)
        if bitmap:
            gdi.DeleteObject(bitmap)
        gdi.DeleteDC(dc)

    sample = [raw[offset:offset + 3] for offset in range(0, len(raw), 64)]
    painted = sum(pixel != b"\xa5\xa5\xa5" for pixel in sample) / len(sample)
    colors = len(set(sample))
    if not rendered or painted <= 0.25 or colors < 4:
        raise RuntimeError("Windows did not render a readable frame from the private desktop.")
    rgb = bytearray(width * height * 3)
    rgb[0::3], rgb[1::3], rgb[2::3] = raw[2::4], raw[1::4], raw[0::4]
    if redact_picker:
        # Shell navigation may mention real host directories. Keep only the known fixed title.
        title = min(height, 26 * max(96, user.GetDpiForWindow(hwnd)) // 96)
        hidden = title * width * 3
        rgb[hidden:] = b"\x25" * (len(rgb) - hidden)

    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

    stride = width * 3
    rows = b"".join(b"\x00" + rgb[i:i + stride] for i in range(0, len(rgb), stride))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)) +
            chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b""))


@contextmanager
def lock_feed(path):
    with (path / "run.lock").open("a+b") as lock:
        try:
            lock.seek(0)
            msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
        except OSError as error:
            raise RuntimeError("A Setup QA run is already using this viewer feed.") from error
        try:
            yield
        finally:
            lock.seek(0)
            msvcrt.locking(lock.fileno(), msvcrt.LK_UNLCK, 1)


def atomic_write(path, data):
    temporary = path.with_name(f".{path.name}-{uuid4().hex}.tmp")
    try:
        with temporary.open("xb") as handle:
            handle.write(data)
        for retry in range(10):
            try:
                temporary.replace(path)
                return
            except PermissionError:
                if retry == 9:
                    raise
                time.sleep(0.03)
    finally:
        temporary.unlink(missing_ok=True)


class ViewerFeed:
    def __init__(self, directory):
        self.directory = directory

    def start_viewer(self):
        script = Path(__file__).resolve().with_name("setup-qa-viewer.ps1")
        if not script.is_file():
            raise FileNotFoundError(script)
        startup = subprocess.STARTUPINFO(dwFlags=subprocess.STARTF_USESHOWWINDOW, wShowWindow=4)  # SW_SHOWNOACTIVATE
        subprocess.Popen(["powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-ExecutionPolicy", "RemoteSigned",
                          "-File", str(script),
                          "-FeedDirectory", str(self.directory)], creationflags=subprocess.CREATE_NO_WINDOW,
                         startupinfo=startup,
                         stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

    def status(self, message):
        line = " ".join(message.splitlines()).strip()
        atomic_write(self.directory / "status.txt", (line + "\n").encode("utf-8"))

    def show(self, hwnd, process, message, redact_picker=False):
        image = capture_private_frame(hwnd, process, redact_picker)
        atomic_write(self.directory / "frame.png", image)
        self.status(message)
        time.sleep(FEED_PAUSE_SECONDS)


def wait_for(check, label, seconds=13):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        time.sleep(0.08)
    raise AssertionError(label)


def window_is_owned(hwnd, process):
    owner = w.DWORD()
    return bool(user.GetWindowThreadProcessId(hwnd, c.byref(owner))) and owner.value == process.pid


def owned_window(process, title, include_hidden=False):
    hwnd = 0
    while hwnd := user.FindWindowExW(0, hwnd, "#32770", title):
        if window_is_owned(hwnd, process) and (include_hidden or user.IsWindowVisible(hwnd)):
            return hwnd


def status(hwnd, text):
    return user.FindWindowExW(hwnd, 0, "Static", text)


def text_of(hwnd, control):
    buffer = c.create_unicode_buffer(2048)
    user.SendMessageW(user.GetDlgItem(hwnd, control), 0x000D, len(buffer), c.addressof(buffer))
    return buffer.value


@contextmanager
def watch_control_caption(process, hwnd, control):
    button = check_win32(user.GetDlgItem(hwnd, control))
    changes = 0

    @WinEventProc
    def on_name_change(_hook, _event, target, _object, _child, _thread, _time):
        nonlocal changes
        if target == button:
            changes += 1

    name_change = 0x800C  # EVENT_OBJECT_NAMECHANGE
    hook = check_win32(user.SetWinEventHook(name_change, name_change, None, on_name_change, process.pid, 0, 0))

    def count():
        message = w.MSG()
        # PeekMessage delivers queued out-of-context WinEvents on this thread.
        while user.PeekMessageW(c.byref(message), None, 0, 0, 1):
            pass
        return changes

    try:
        yield count
    finally:
        check_win32(user.UnhookWinEvent(hook))


def enabled(hwnd, control):
    return user.IsWindowEnabled(user.GetDlgItem(hwnd, control))


def visible(hwnd, control):
    return user.IsWindowVisible(user.GetDlgItem(hwnd, control))


def bounds(hwnd, control):
    previous = check_win32(user.SetThreadDpiAwarenessContext(w.HANDLE(-4)))
    try:
        rect = w.RECT()
        check_win32(user.GetWindowRect(user.GetDlgItem(hwnd, control), c.byref(rect)))
        return rect
    finally:
        check_win32(user.SetThreadDpiAwarenessContext(previous))


def set_edit(hwnd, value):
    text = c.create_unicode_buffer(value)
    user.SendMessageW(user.GetDlgItem(hwnd, CODE), 0x000C, 0, c.addressof(text))


def click(hwnd, button):
    user.PostMessageW(hwnd, 0x0111, button, 0)


def checked(hwnd, control):
    return user.SendMessageW(user.GetDlgItem(hwnd, control), 0x00F0, 0, 0) == 1


def set_checked(hwnd, control, value):
    user.SendMessageW(user.GetDlgItem(hwnd, control), 0x00F1, value, 0)
    click(hwnd, control)


def open_picker(process, hwnd):
    last_click = 0.0

    def try_picker():
        nonlocal last_click
        picker = owned_window(process, "Choose the WoW Forever folder")
        if not picker and enabled(hwnd, BROWSE) and time.monotonic() - last_click > 1:
            last_click = time.monotonic()
            click(hwnd, BROWSE)
        return picker

    try:
        return wait_for(try_picker, "native Windows folder picker")
    except AssertionError as error:
        raise AssertionError(f"{error}. Setup message: {text_of(hwnd, 114)!r}") from error


def choice_index(hwnd, name, control=CHARACTER):
    combo = user.GetDlgItem(hwnd, control)
    for index in range(user.SendMessageW(combo, 0x0146, 0, 0)):
        label = c.create_unicode_buffer(128)
        user.SendMessageW(combo, 0x0148, index, c.addressof(label))
        if label.value == name:
            return index
    return None


def choose(hwnd, index, control=CHARACTER):
    combo = user.GetDlgItem(hwnd, control)
    user.SendMessageW(combo, 0x014E, index, 0)
    user.SendMessageW(hwnd, 0x0111, (1 << 16) | control, combo)


def launch(exe, origin, env, desktop, startup=False):
    process = DesktopProcess(exe, origin, env, desktop, startup=startup)
    try:
        return process, wait_for(lambda: owned_window(process, TITLE), "setup dialog did not open")
    except BaseException:
        process.terminate()
        process.wait()
        raise


def close(process, hwnd):
    try:
        confirmation = owned_window(process, "Unlink channel")
        if confirmation:
            click(confirmation, 7)
            wait_for(lambda: not owned_window(process, "Unlink channel"), "unlink confirmation closed")
        click(open_doctor(process, hwnd), QUIT)
        code = process.wait(timeout=5)
    except (subprocess.TimeoutExpired, AssertionError):
        process.terminate()
        process.wait()
        raise
    assert code == 0


def open_doctor(process, hwnd):
    existing = owned_window(process, DOCTOR_TITLE)
    if existing:
        return existing
    click(hwnd, DOCTOR)
    return wait_for(lambda: owned_window(process, DOCTOR_TITLE), "Doctor dialog did not open")


def write_save(wow, name, version, stamp, xp, suffix=""):
    path = wow / "WTF" / "Account" / "Fixture" / "Realm" / name / "SavedVariables" / "ForeverXPTracker.lua"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(f'ForeverXPTrackerSnapshot = "FXP{version}|{stamp}|25|{xp}|42000|{name.encode().hex()}{suffix}"', encoding="utf-8")


def prepare_profile(profile, capture_clipboard=False):
    wow = profile / "Custom WoW" / "_forever_"
    wow.mkdir(parents=True)
    (wow / "Wow.exe").touch()
    prefs = profile / "ForeverXP"
    prefs.mkdir()
    (prefs / "wow-folder.txt").write_text(str(wow), encoding="utf-8")
    env = dict(os.environ, LOCALAPPDATA=str(profile), NO_PROXY="127.0.0.1", FOREVER_XP_QA_PROFILE="1")
    if capture_clipboard:
        env["FOREVER_XP_QA_CAPTURE_CLIPBOARD"] = "1"
    return wow, prefs, env


def seed_saves(wow):
    stamp = int(time.time()) - 20
    write_save(wow, LEAF, 3, stamp, 2345, FXP3_SUFFIX)
    write_save(wow, SPARE, 1, stamp - 10, 2300)
    return stamp


def waiting_choice(hwnd, name, control=CHARACTER):
    def found():
        index = choice_index(hwnd, name, control)
        return (index,) if index is not None and enabled(hwnd, control) else None
    return wait_for(found, f"{name} available in picker")[0]


def row_with(hwnd, slots, label):
    return next((slot for slot in slots if visible(hwnd, slot) and text_of(hwnd, slot).startswith(label)), None)


def add_character(hwnd, character, channel):
    choose(hwnd, waiting_choice(hwnd, character, CHARACTER), CHARACTER)
    choose(hwnd, waiting_choice(hwnd, channel, CHANNEL), CHANNEL)
    wait_for(lambda: visible(hwnd, ADD) and enabled(hwnd, ADD), "character can be added")
    click(hwnd, ADD)


def edit_character(hwnd, character, channel=None, replacement=None):
    row = wait_for(lambda: row_with(hwnd, CHARACTER_ROWS, character), "assigned character row")
    if replacement is not None:
        choose(hwnd, waiting_choice(hwnd, replacement, row), row)
    if channel is not None:
        choose(hwnd, waiting_choice(hwnd, channel, row + 1), row + 1)
    wait_for(lambda: enabled(hwnd, row + 4) and text_of(hwnd, row + 4).replace("&", "") == "Apply",
             "edited character has an Apply action")
    return row


def change_character(hwnd, character, channel=None, replacement=None):
    click(hwnd, edit_character(hwnd, character, channel, replacement) + 4)


def link_channel(hwnd, code):
    wait_for(lambda: visible(hwnd, CODE) and enabled(hwnd, LINK), "Link Channel entry available")
    set_edit(hwnd, code)
    click(hwnd, LINK)


def close_dialog(process, dialog, title):
    user.PostMessageW(dialog, 0x0010, 0, 0)
    wait_for(lambda: not owned_window(process, title), f"{title} closed")


def inspect_doctor(process, hwnd, prefs, feed, step):
    doctor = open_doctor(process, hwnd)
    copy = prefs / "doctor-report.txt"
    displayed = wait_for(lambda: text_of(doctor, REPORT), "Doctor displays a report")
    wait_for(lambda: copy.exists() and copy.read_text(encoding="utf-8") == displayed.replace("\r\n", "\n"),
             "opening Doctor copied the displayed report")
    assert "Forever XP Doctor" in displayed and BUNDLE_VERSION in displayed
    assert str(prefs.parent) not in displayed and TOKEN not in displayed and "Test Player" not in displayed
    if feed:
        feed.show(doctor, process, step)
    return doctor, displayed


def exercise(exe, server, profile, desktop, feed):
    state = server.state
    origin = f"http://127.0.0.1:{server.server_port}"
    wow, prefs, env = prepare_profile(profile, capture_clipboard=True)
    tracker = wow / "Interface" / "AddOns" / "ForeverXPTracker"
    toc_file = tracker / "ForeverXPTracker.toc"
    bundled_toc = (ADDON / toc_file.name).read_bytes()

    state["protected_status"] = False
    state["api_version"] = 2
    state["character_replacement"] = False
    process, hwnd = launch(exe, origin, env, desktop)
    try:
        assert not user.GetMenu(hwnd), "Setup should not have a Help menu bar"
        assert text_of(hwnd, BOARD_GROUP) == "Channel Links" and text_of(hwnd, CHARACTER_GROUP) == "Characters"
        status_box, boards_box, characters_box = [bounds(hwnd, control) for control in
                                                  (STATUS_GROUP, BOARD_GROUP, CHARACTER_GROUP)]
        assert status_box.left == boards_box.left == characters_box.left
        assert boards_box.right == characters_box.right > status_box.right
        assert not row_with(hwnd, BOARD_ROWS, "#") and not row_with(hwnd, CHARACTER_ROWS, "PVE |")
        code_box, link_action, character_hint = (bounds(hwnd, control) for control in (CODE, LINK, CHARACTER_HINT))
        # Windows visual styles paint the push button one pixel inside its window.
        insets = code_box.top - link_action.top, link_action.bottom - code_box.bottom
        assert insets in {(0, 0), (1, 1)}, f"Link Channel row has asymmetric vertical inset {insets}"
        assert link_action.right - link_action.left < (code_box.right - code_box.left) / 2
        assert 0 <= boards_box.bottom - link_action.bottom <= link_action.bottom - link_action.top
        assert 0 <= characters_box.bottom - character_hint.bottom <= character_hint.bottom - character_hint.top
        assert visible(hwnd, STARTUP) and checked(hwnd, STARTUP)
        assert visible(hwnd, BACKGROUND) and checked(hwnd, BACKGROUND)
        assert bounds(hwnd, STARTUP).top < bounds(hwnd, BACKGROUND).top < bounds(hwnd, AUTO_UPDATE).top
        assert not visible(hwnd, BACKGROUND_WARNING)
        assert visible(hwnd, AUTO_UPDATE) and checked(hwnd, AUTO_UPDATE)
        assert not visible(hwnd, BROWSE) and not visible(hwnd, INSTALL)
        wait_for(lambda: toc_file.exists() and toc_file.read_bytes() == bundled_toc, "automatically installed bundled tracker")
        assert (tracker / "Tracker.lua").read_bytes() == (ADDON / "Tracker.lua").read_bytes()
        wait_for(lambda: text_of(hwnd, HEADING) == "err: incompatible server", "specific server compatibility error")
        assert not enabled(hwnd, LINK)

        doctor, report = inspect_doctor(process, hwnd, prefs, feed, "Doctor with incompatible server and automatic tracker")
        assert checked(doctor, TRAY_ICON) and "Show tray icon · On" in report
        assert "Run in background · On" in report
        assert "Incompatible API" in report and "Found on" in report
        picker = open_picker(process, doctor)
        if feed:
            feed.show(picker, process, "Native folder picker opened · File listings hidden", redact_picker=True)
        user.PostMessageW(picker, 0x0010, 0, 0)
        wait_for(lambda: enabled(doctor, BROWSE), "native folder picker cancellation restored Doctor")
        close_dialog(process, doctor, DOCTOR_TITLE)

        old_toc = b"".join(b"## Version: 0.1.3\r\n" if line.startswith(b"## Version:") else line
                           for line in bundled_toc.splitlines(keepends=True))
        assert old_toc != bundled_toc
        toc_file.write_bytes(old_toc)
        wait_for(lambda: toc_file.read_bytes() == bundled_toc, "auto-updated an older managed tracker")

        state["api_version"] = 1
        state["protected_status"] = True
        wait_for(lambda: visible(hwnd, CODE) and enabled(hwnd, LINK) and text_of(hwnd, HEADING) == "err: link a channel",
                 "Setup can link a channel when public status requires a device credential")
        assert text_of(hwnd, ACCOUNT) == "Test mode uses sample codes."
        link_channel(hwnd, "ZZZZZZZZZZZZZZZZ")
        wait_for(lambda: text_of(hwnd, NOTICE) == "Use a sample code in this test window.",
                 "rejected code explains that Test uses sample codes")
        assert not state["linked"] and state["pairs"] == 0
        if feed:
            feed.show(hwnd, process, "First action is linking a channel")
        link_channel(hwnd, LINK_CODE)
        wait_for(lambda: state["linked"] == {"20"} and "Test Player" in text_of(hwnd, ACCOUNT)
                 and row_with(hwnd, BOARD_ROWS, "#forever-party"),
                 "linked the issuing board and showed the Discord account")
        assert not owned_window(process, "Confirm Discord account")
        assert not state["assignments"] and not state["uploads"]
        wait_for(lambda: any(prefs.glob("device-*.bin")), "device link persisted")
        credentials = list(prefs.glob("device-*.bin"))
        assert len(credentials) == 1 and TOKEN.encode() not in credentials[0].read_bytes()

        stamp = seed_saves(wow)
        add_character(hwnd, "PVE | " + LEAF, "#forever-party")
        wait_for(lambda: state["assignments"] == {"leaf": "20"}, "saved first character assignment")
        wait_for(lambda: state["uploads"], "selected XP upload")
        assert state["uploads"][0] == {
            "saved_at": stamp, "level": 25, "xp": 2345, "max_xp": 42000,
            "addon_version": BUNDLE_VERSION, "capture_event": "PLAYER_ENTERING_WORLD", "client_version": BUNDLE_VERSION,
        }
        wait_for(lambda: text_of(hwnd, HEADING) == "OK", "dashboard ready after first share")
        first_row = wait_for(lambda: row_with(hwnd, CHARACTER_ROWS, "PVE | " + LEAF), "first sharing row")
        assert not enabled(hwnd, first_row) and enabled(hwnd, first_row + 1)
        state["character_replacement"] = True
        wait_for(lambda: enabled(hwnd, first_row), "replacement enabled when the server advertises it")
        if feed:
            feed.show(hwnd, process, "Ready dashboard with linked account")

        assert not row_with(hwnd, BOARD_ROWS, "#weekend-party")
        link_channel(hwnd, SECOND_LINK_CODE)
        wait_for(lambda: state["linked"] == {"20", "21"} and row_with(hwnd, BOARD_ROWS, "#weekend-party"),
                 "linked a second board to the same device")
        write_save(wow, SPARE, 3, stamp + 2, 2300, FXP3_SUFFIX)
        choose(hwnd, waiting_choice(hwnd, "PVE | " + SPARE))
        choose(hwnd, waiting_choice(hwnd, "#weekend-party", CHANNEL), CHANNEL)
        wait_for(lambda: enabled(hwnd, ADD), "second character can be added")
        state["character_reads_unavailable"] = True
        wait_for(lambda: text_of(hwnd, HEADING) == "err: sync unavailable", "character read failure reports a sync interruption")
        assert enabled(hwnd, ADD) and enabled(hwnd, first_row + 4), "a failed character read disabled available actions"
        assert text_of(hwnd, NOTICE) == "Character sync interrupted. Retrying…"
        requests = state["assignment_requests"]
        started, release = threading.Event(), threading.Event()
        with watch_control_caption(process, hwnd, first_row + 4) as caption_changes:
            edit_character(hwnd, "PVE | " + LEAF, "#weekend-party")
            wait_for(caption_changes, "a changed action caption raised a native event")
            before_restore = caption_changes()
            choose(hwnd, waiting_choice(hwnd, "#forever-party", first_row + 1), first_row + 1)
            wait_for(lambda: caption_changes() > before_restore, "restoring Remove raised a native caption event")
            before_refresh = caption_changes()
            server.status_hold = (started, release)
            try:
                assert started.wait(10), "background status request did not start"
                assert caption_changes() == before_refresh, "background refresh rewrote the unchanged Remove caption"
                for control in (ADD, LINK, BOARD_ROWS[0] + 3, BOARD_ROWS[1] + 1, first_row + 4):
                    assert enabled(hwnd, control), f"available control {control} was disabled by background refresh"
                assert not enabled(hwnd, BOARD_ROWS[0] + 1), "first board cannot move up"
                doctor = open_doctor(process, hwnd)
                assert enabled(doctor, BROWSE), "Doctor folder picker was disabled by background refresh"
                close_dialog(process, doctor, DOCTOR_TITLE)
                click(hwnd, ADD)
                wait_for(lambda: not enabled(hwnd, ADD), "Setup accepted Add during background refresh", seconds=2)
                assert state["assignment_requests"] == requests, "Add ran before the background refresh finished"
            finally:
                server.status_hold = None
                release.set()
        wait_for(lambda: state["assignments"] == {"leaf": "20", "spare": "21"}, "different character on each linked board")
        assert state["assignment_requests"] == requests + 1, "queued Add should save exactly once"
        state["character_reads_unavailable"] = False
        change_character(hwnd, "PVE | " + LEAF, "#weekend-party")
        wait_for(lambda: state["assignments"] == {"leaf": "21", "spare": "21"}, "moving a character leaves one destination")
        wait_for(lambda: enabled(hwnd, BOARD_ROWS[1] + 1) and enabled(hwnd, CHARACTER_ROWS[1] + 2),
                 "row move actions available")
        assert bounds(hwnd, BOARD_ROWS[1] + 3).right == bounds(hwnd, CHARACTER_ROWS[1] + 4).right
        expected_boards = tuple(text_of(hwnd, row) for row in reversed(BOARD_ROWS[:2]))
        expected_characters = tuple(text_of(hwnd, row) for row in reversed(CHARACTER_ROWS[:2]))
        click(hwnd, BOARD_ROWS[1] + 1)
        click(hwnd, CHARACTER_ROWS[1] + 2)
        wait_for(lambda: tuple(text_of(hwnd, row) for row in BOARD_ROWS[:2]) == expected_boards
                 and tuple(text_of(hwnd, row) for row in CHARACTER_ROWS[:2]) == expected_characters,
                 "both row orders changed")
        assert state["assignments"] == {"leaf": "21", "spare": "21"}
        write_save(wow, RESERVE, 3, stamp + 3, 1234, FXP3_SUFFIX)
        row = edit_character(hwnd, "PVE | " + SPARE, replacement="PVE | " + RESERVE)
        assert row == CHARACTER_ROWS[0]
        assert state["assignments"] == {"leaf": "21", "spare": "21"}
        state["drop_replacement_reply"] = True
        click(hwnd, row + 4)
        wait_for(lambda: state["assignments"] == {"leaf": "21", "reserve": "21"}
                 and state["lost_replacement"] == ("spare", "reserve") and not state["drop_replacement_reply"]
                 and text_of(hwnd, row + 4) == "Remove", "Setup reconciled a replacement after its response was lost")
        expected_characters = tuple(label.replace(SPARE, RESERVE) for label in expected_characters)
        assert tuple(text_of(hwnd, row) for row in CHARACTER_ROWS[:2]) == expected_characters
        if feed:
            feed.show(hwnd, process, "Two channel links and two inline character rows")
        set_checked(hwnd, STARTUP, False)
    finally:
        close(process, hwnd)

    state["misrouted"] = True
    if feed:
        feed.status("Restarting Setup with its saved PC link")
    process, hwnd = launch(exe, origin, env, desktop)
    try:
        wait_for(lambda: "Test Player" in text_of(hwnd, ACCOUNT) and text_of(hwnd, HEADING) == "err: server unavailable",
                 "generic gateway 404 retained the saved account on restart")
        assert credentials[0].exists() and state["pairs"] == 2
        assert not checked(hwnd, STARTUP) and checked(hwnd, AUTO_UPDATE)
        if feed:
            feed.show(hwnd, process, "Mock API offline · Saved PC link retained")
        state["misrouted"] = False
        wait_for(lambda: text_of(hwnd, HEADING) == "OK", "saved channels and character assignments recovered")
        assert tuple(text_of(hwnd, row) for row in BOARD_ROWS[:2]) == expected_boards
        assert tuple(text_of(hwnd, row) for row in CHARACTER_ROWS[:2]) == expected_characters
        row = edit_character(hwnd, "PVE | " + RESERVE, "#forever-party", "PVE | " + SPARE)
        state["assignments"]["spare"] = "22"
        click(hwnd, row + 4)
        wait_for(lambda: text_of(hwnd, NOTICE) == "Sharing changed. Choose another saved character or link its current board.",
                 "a conflicting assignment leaves the existing row intact")
        assert state["assignments"] == {"leaf": "21", "reserve": "21", "spare": "22"}
        del state["assignments"]["spare"]
        change_character(hwnd, "PVE | " + RESERVE, "#forever-party", "PVE | " + SPARE)
        wait_for(lambda: state["assignments"] == {"leaf": "21", "spare": "20"}
                 and text_of(hwnd, row + 4) == "Remove", "one Apply changes both fields")
        assert text_of(hwnd, row) == "PVE | " + SPARE
        doctor, report = inspect_doctor(process, hwnd, prefs, feed, "Ready Doctor copied without private account data")
        assert "2 channels" in report and "Connected" in report
        close_dialog(process, doctor, DOCTOR_TITLE)
        row = wait_for(lambda: row_with(hwnd, CHARACTER_ROWS, "PVE | " + SPARE), "character to remove")
        click(hwnd, row + 4)
        wait_for(lambda: state["assignments"] == {"leaf": "21"}, "cleared one character, preserving the other")
        uploads = state["uploaded_ids"].count("spare")
        scans = state["scans"]
        write_save(wow, SPARE, 3, stamp + 4, 2301, FXP3_SUFFIX)
        wait_for(lambda: state["scans"] >= scans + 2, "tracking check after removing one assignment")
        assert state["uploaded_ids"].count("spare") == uploads and not server.error.is_set()
        state["unavailable_boards"].add("21")
        state["offline"] = True
        wait_for(lambda: text_of(hwnd, HEADING) == "err: server unavailable", "mock outage prompts a board refresh")
        state["offline"] = False
        row = wait_for(lambda: row_with(hwnd, BOARD_ROWS, "Unavailable board"), "unavailable channel shown inline")
        wait_for(lambda: enabled(hwnd, row + 3), "unavailable channel can be unlinked")
        click(hwnd, row + 3)
        confirmation = wait_for(lambda: owned_window(process, "Unlink channel"), "unlink asks for confirmation")
        state["linked"].update(EXTRA_BOARDS)
        click(confirmation, 6)
        wait_for(lambda: state["linked"] == {"20", *EXTRA_BOARDS}, "unlinked inaccessible board from this PC")
        assert state["assignments"] == {"leaf": "21"}
        wait_for(lambda: visible(hwnd, BOARD_SCROLL), "eight linked boards activate the scrollbar")
        user.SendMessageW(hwnd, 0x0115, 7, user.GetDlgItem(hwnd, BOARD_SCROLL))  # WM_VSCROLL, SB_BOTTOM
        wait_for(lambda: row_with(hwnd, BOARD_ROWS, "#fixture-28"), "last linked board reachable with scrolling")
        if feed:
            feed.show(hwnd, process, "Channel rows after scrolling to the end")
    finally:
        close(process, hwnd)


@contextmanager
def mock_fixture(stage):
    with FixtureServer() as fixture, tempfile.TemporaryDirectory(prefix="profile-", dir=stage) as directory:
        profile = Path(directory).resolve(strict=True)
        assert profile.parent == stage
        threading.Thread(target=fixture.serve_forever, daemon=True).start()
        try:
            yield fixture, profile
        finally:
            fixture.shutdown()


def verify_background(exe, fixture, profile, desktop):
    wow, prefs, env = prepare_profile(profile, capture_clipboard=True)
    config = prefs / "setup-fixture-settings.txt"
    config.write_text("run_at_startup=0\nauto_update=1\n", encoding="utf-8")
    origin = f"http://127.0.0.1:{fixture.server_port}"
    process, hwnd = launch(exe, origin, env, desktop)
    try:
        assert not checked(hwnd, STARTUP) and checked(hwnd, BACKGROUND)
        doctor = open_doctor(process, hwnd)
        assert checked(doctor, TRAY_ICON)
        set_checked(doctor, TRAY_ICON, False)
        wait_for(lambda: "Show tray icon · Off" in text_of(doctor, REPORT), "Doctor reflects the tray preference")
        close_dialog(process, doctor, DOCTOR_TITLE)
        link_channel(hwnd, "ZZZZZZZZZZZZZZZZ")
        wait_for(lambda: visible(hwnd, NOTICE), "link guidance is visible")
        set_checked(hwnd, BACKGROUND, False)
        wait_for(lambda: visible(hwnd, BACKGROUND_WARNING), "background-off warning is visible")
        assert text_of(hwnd, BACKGROUND_WARNING) == "Keep this window open to sync XP."
        assert visible(hwnd, NOTICE) and bounds(hwnd, NOTICE).bottom <= bounds(hwnd, BACKGROUND_WARNING).top + 1
        check_win32(user.PostMessageW(hwnd, 0x0010, 0, 0))  # WM_CLOSE from the title bar.
        code = process.wait(timeout=5)
    except BaseException:
        process.terminate()
        process.wait()
        raise
    assert code == 0
    assert set(config.read_text(encoding="utf-8").splitlines()) == {
        "run_at_startup=0", "auto_update=1", "run_in_background=0", "show_tray_icon=0",
    }

    process, hwnd = launch(exe, origin, env, desktop, startup=True)
    try:
        assert not checked(hwnd, BACKGROUND) and visible(hwnd, BACKGROUND_WARNING)
        assert not checked(hwnd, STARTUP) and checked(hwnd, AUTO_UPDATE)
        doctor = open_doctor(process, hwnd)
        report = text_of(doctor, REPORT)
        assert not checked(doctor, TRAY_ICON)
        assert "Run in background · Off" in report and "Show tray icon · Off" in report
        close_dialog(process, doctor, DOCTOR_TITLE)
        link_channel(hwnd, LINK_CODE)
        wait_for(lambda: row_with(hwnd, BOARD_ROWS, "#forever-party"), "board is linked for hidden sync")
        stamp = seed_saves(wow)
        add_character(hwnd, "PVE | " + LEAF, "#forever-party")
        wait_for(lambda: any(upload["xp"] == 2345 for upload in fixture.state["uploads"]),
                 "the initial character save was uploaded")
        set_checked(hwnd, BACKGROUND, True)
        wait_for(lambda: not visible(hwnd, BACKGROUND_WARNING), "background mode removed the warning")
        check_win32(user.PostMessageW(hwnd, 0x0010, 0, 0))
        wait_for(lambda: not user.IsWindowVisible(hwnd), "title-bar close hid Setup")
        assert kernel.WaitForSingleObject(process.handle, 0) == 0x102  # The process is still running.
        write_save(wow, LEAF, 3, stamp + 1, 4200, FXP3_SUFFIX)
        wait_for(lambda: any(upload["xp"] == 4200 for upload in fixture.state["uploads"]),
                 "Setup uploaded fresh XP while hidden with the icon disabled")
        check_win32(user.PostMessageW(hwnd, 0x0016, 1, 0))  # WM_ENDSESSION.
        code = process.wait(timeout=5)
    except BaseException:
        process.terminate()
        process.wait()
        raise
    assert code == 0


def verify_hidden_activation(exe, stage, desktop):
    with tempfile.TemporaryDirectory(prefix="activation-", dir=stage) as directory:
        _, prefs, env = prepare_profile(Path(directory))
        # A fresh profile, no enrollment, no release check, and no traffic to the live API.
        env.update(FOREVER_XP_SERVER_ORIGIN="https://tracker.invalid", HTTPS_PROXY="http://127.0.0.1:1", NO_PROXY="")
        (prefs / "setup-settings.txt").write_text("run_at_startup=0\nauto_update=0\n"
                                                "run_in_background=1\nshow_tray_icon=0\n", encoding="utf-8")
        process = DesktopProcess(exe, None, env, desktop, startup=True)
        title = f"Forever XP Setup {BUNDLE_VERSION}"
        try:
            hwnd = wait_for(lambda: owned_window(process, title, include_hidden=True), "startup created a window")
            wait_for(lambda: text_of(hwnd, HEADING) == "err: server unavailable", "hidden startup finished checking")
            wait_for(lambda: not user.IsWindowVisible(hwnd), "startup was hidden with background mode on")
            reopened = DesktopProcess(exe, None, env, desktop)
            try:
                code = reopened.wait(timeout=5)
            except BaseException:
                reopened.terminate()
                reopened.wait()
                raise
            assert code == 0
            wait_for(lambda: owned_window(process, title) == hwnd,
                     "the same executable showed the existing window without a tray icon")
        except BaseException:
            process.terminate()
            process.wait()
            raise
        close(process, hwnd)


def run(executable, stage, feed):
    with private_desktop() as desktop:
        with mock_fixture(stage) as (fixture, profile):
            exercise(executable, fixture, profile, desktop, feed)
        with mock_fixture(stage) as (fixture, profile):
            verify_background(executable, fixture, profile, desktop)
        verify_hidden_activation(executable, stage, desktop)


def run_manual(executable, stage):
    with mock_fixture(stage) as (fixture, profile):
        wow, _, env = prepare_profile(profile)
        stamp = seed_saves(wow)
        write_save(wow, SPARE, 3, stamp - 10, 2300, FXP3_SUFFIX)
        origin = f"http://127.0.0.1:{fixture.server_port}"
        print(f"#forever-party code {LINK_CODE}\n#weekend-party code {SECOND_LINK_CODE}", flush=True)
        print("Choose Quit in Doctor or the tray to end manual QA and remove the temporary profile.", flush=True)
        process = subprocess.Popen([executable, "--server", origin], env=env, cwd=executable.parent,
                                   creationflags=subprocess.CREATE_NO_WINDOW)
        try:
            code = process.wait()
            if code != 0:
                raise subprocess.CalledProcessError(code, process.args)
        finally:
            if process.poll() is None:
                process.terminate()
                process.wait()
    print("Manual QA fixture cleaned up.")


def run_integration(executable, stage, control, origin, database):
    for address in (control, origin):
        parsed = urlsplit(address)
        if parsed.scheme != "http" or parsed.hostname not in {"127.0.0.1", "::1"} or not parsed.port:
            raise ValueError("The integration runner requires isolated loopback origins.")
    db_url = Path(database).resolve(strict=True).as_uri() + "?mode=ro"
    http = build_opener(ProxyHandler({}))
    def assert_denied(request):
        try:
            with http.open(request, timeout=5):
                raise AssertionError("the API returned a response without valid credentials")
        except HTTPError as error:
            with error:
                assert error.code == 404 and not error.read()

    assert_denied(origin + "/api/v1/status")

    def request(path, method="GET"):
        with http.open(Request(control + path, method=method), timeout=12) as response:
            return json.load(response)

    def query(sql):
        with closing(sqlite3.connect(db_url, uri=True, timeout=1)) as connection:
            return connection.execute(sql).fetchall()

    def wait_for_broker():
        wait_for(lambda: request("/broker/ready"), "Discord fixture broker has capacity for the next action")

    def interact(channel, action, followup=False):
        wait_for_broker()
        interaction = request(f"/interactions/{channel}/{action}", "POST")
        path = f"/interactions/{interaction}"

        def completed():
            exchange = request(path)
            return exchange if exchange["edit" if followup else "reply"] else None

        exchange = wait_for(completed, f"Discord {action} completed")
        reply = exchange["reply"]
        assert reply["type"] == (5 if followup else 4)
        assert reply["data"]["flags"] & 64, f"{action} disclosed the private reply"
        return exchange["edit"] if followup else reply["data"]

    def code(channel, action):
        response = interact(channel, action)
        match = re.search(r"\n```\n([A-Z2-7]{16})\n```\n", response["content"])
        assert match and response["content"].startswith(f"## Link your PC to <#{channel}>")
        assert "**Forever XP Setup → Channel Links**" in response["content"]
        assert re.search(r"Expires <t:\d+:R>", response["content"])
        controls = response["components"][0]["components"]
        assert [(control["custom_id"], control["label"], control["style"]) for control in controls] == [
            ("xp:pc-links", "PC links", 2)]
        return match[1]

    def assert_code_rejected(value):
        replay = Request(origin + "/api/v1/channel-links", data=json.dumps({"code": value}).encode(),
                         headers={"Content-Type": "application/json"})
        assert_denied(replay)

    def board(channel):
        return request(f"/boards/{channel}")

    def board_with_xp(channel, character, xp):
        def checked():
            message = board(channel)
            return message if message["chart"] and character in message["content"] and xp in message["content"] else None

        return wait_for(checked, f"#{channel} board contains {character} with {xp} and an uploaded PNG")

    def checkpoint(message):
        print(message, flush=True)

    denied = interact("20", "denied-board")
    assert "Manage Channels" in denied["content"] and not board("20")["id"]
    for channel in ("20", "21"):
        reply = interact(channel, "xp-board", followup=True)
        message = board(channel)
        assert reply["content"].endswith(f"/10/{channel}/{message['id']})")
        assert [item["custom_id"] for item in message["components"][0]["components"]] == ["xp:pair", "xp:gap", "xp:range"]
        assert not message["chart"]
    checkpoint("Discord /xp-board verified channel-manager access and created both private boards.")

    with private_desktop() as desktop, tempfile.TemporaryDirectory(prefix="integration-", dir=stage) as directory:
        profile = Path(directory).resolve(strict=True)
        assert profile.parent == stage
        wow, prefs, env = prepare_profile(profile, capture_clipboard=True)
        process, hwnd = launch(executable, origin, env, desktop)
        try:
            tracker = wow / "Interface" / "AddOns" / "ForeverXPTracker"
            for filename in ("ForeverXPTracker.toc", "Tracker.lua"):
                source, installed = ADDON / filename, tracker / filename
                expected = source.read_bytes()
                wait_for(lambda: installed.is_file() and installed.read_bytes() == expected,
                         f"fresh Setup installed the shipped {filename}")
            assert checked(hwnd, STARTUP) and checked(hwnd, AUTO_UPDATE)
            first = code("20", "xp-link")
            wait_for_broker()
            link_channel(hwnd, first)
            wait_for(lambda: row_with(hwnd, BOARD_ROWS, "#forever-party") and "Test Player" in text_of(hwnd, ACCOUNT),
                     "first paired board shows the Discord display name")
            assert_code_rejected(first)
            assert not row_with(hwnd, BOARD_ROWS, "#weekend-party")
            credentials = wait_for(lambda: list(prefs.glob("device-*.bin")), "Windows persisted a DPAPI PC link")
            assert len(credentials) == 1
            checkpoint("Fresh Setup installed the tracker and redeemed a one-time /xp-link code.")

            stamp = seed_saves(wow)
            wait_for_broker()
            add_character(hwnd, "PVE | " + LEAF, "#forever-party")
            first_board = board_with_xp("20", LEAF, "2,345 / 42,000 XP")
            assert SPARE not in first_board["content"] and not board("21")["chart"]
            mentions = first_board["allowed_mentions"]
            assert mentions is not None and not any(mentions.values())
            assert query("SELECT COUNT(*) FROM characters") == [(2,)]
            assert query("SELECT saved_at,level,xp,max_xp,addon_version,capture_event,client_version "
                         "FROM latest_character_snapshots") == [
                             (stamp, 25, 2345, 42000, BUNDLE_VERSION, "PLAYER_ENTERING_WORLD", BUNDLE_VERSION)]
            preview = interact("20", "gap", followup=True)
            assert preview["chart"] == first_board["chart"] and preview["content"] == first_board["content"]
            assert preview["components"][0]["components"][0]["url"].endswith("/10/20/" + first_board["id"])
            checkpoint("Only the selected character uploaded XP and capture metadata. Refresh levels returned the same chart privately.")

            second = code("21", "pair")
            wait_for_broker()
            link_channel(hwnd, second)
            try:
                wait_for(lambda: row_with(hwnd, BOARD_ROWS, "#weekend-party"),
                         "paired the second board using its Link Channel button")
            except AssertionError:
                checkpoint(f"Setup: {text_of(hwnd, HEADING)!r}, notice={text_of(hwnd, NOTICE)!r}, "
                           f"code present={bool(text_of(hwnd, CODE))}, "
                           f"channels={query('SELECT discord_channel_id FROM device_channel_links')}, "
                           f"unredeemed codes={query('SELECT COUNT(*) FROM pairing_codes')}")
                raise
            assert query("SELECT COUNT(*) FROM linked_devices") == [(1,)]
            assert query("SELECT discord_channel_id FROM device_channel_links ORDER BY 1") == [("20",), ("21",)]
            write_save(wow, SPARE, 3, stamp + 2, 2300, FXP3_SUFFIX)
            wait_for_broker()
            add_character(hwnd, "PVE | " + SPARE, "#weekend-party")
            board_with_xp("21", SPARE, "2,300 / 42,000 XP")
            wait_for_broker()
            change_character(hwnd, "PVE | " + LEAF, "#weekend-party")
            moved = board_with_xp("21", LEAF, "2,345 / 42,000 XP")
            assert SPARE in moved["content"]
            wait_for(lambda: LEAF not in board("20")["content"] and not board("20")["chart"], "move cleared the previous board")
            assert board("20")["id"] == first_board["id"]
            checkpoint("A second board linked to the same PC. Moving a character updated both existing boards.")

            request("/api/stop", "POST")
            wait_for(lambda: text_of(hwnd, HEADING) == "err: server unavailable", "open Setup reported the service interruption")
            assert "Test Player" in text_of(hwnd, ACCOUNT) and credentials[0].exists()
            write_save(wow, LEAF, 3, stamp + 5, 15670, FXP3_SUFFIX)
            checkpoint("The API stopped with Setup open. Setup retained the PC link and a newer save was written during the outage.")
        finally:
            close(process, hwnd)

        process, hwnd = launch(executable, origin, env, desktop)
        try:
            wait_for(lambda: text_of(hwnd, HEADING) == "err: server unavailable" and "Test Player" in text_of(hwnd, ACCOUNT),
                     "restarting Setup during the outage preserved the signed-in account")
            request("/api/start", "POST")
            wait_for(lambda: text_of(hwnd, HEADING) == "OK" and row_with(hwnd, BOARD_ROWS, "#weekend-party")
                     and row_with(hwnd, CHARACTER_ROWS, "PVE | " + LEAF), "reconnected with saved channels and shares")
            updated = board_with_xp("21", LEAF, "15,670 / 42,000 XP")
            assert updated["id"] == moved["id"] and updated["chart"] != moved["chart"]
            assert query("SELECT COUNT(*) FROM linked_devices") == [(1,)]
            assert len(list(prefs.glob("device-*.bin"))) == 1
            doctor, report = inspect_doctor(process, hwnd, prefs, None, "Recovered")
            assert "2 channels" in report and "Server · Connected" in report.splitlines()
            close_dialog(process, doctor, DOCTOR_TITLE)
            checkpoint("After restarting Setup and the Go service, the same PC link recovered and the newer save updated the existing chart.")

            write_save(wow, RESERVE, 3, stamp + 6, 1234, FXP3_SUFFIX)
            wait_for_broker()
            row = edit_character(hwnd, "PVE | " + LEAF, "#forever-party", "PVE | " + RESERVE)
            assert LEAF in board("21")["content"] and RESERVE not in board("20")["content"]
            click(hwnd, row + 4)
            replaced = board_with_xp("20", RESERVE, "1,234 / 42,000 XP")
            assert replaced["id"] == first_board["id"]
            wait_for(lambda: LEAF not in board("21")["content"] and SPARE in board("21")["content"],
                     "replacing both fields preserved the other character on its original board")
            checkpoint("One Apply replaced the character and channel on an existing row.")

            wait_for_broker()
            row = wait_for(lambda: row_with(hwnd, CHARACTER_ROWS, "PVE | " + RESERVE), "shared character row")
            click(hwnd, row + 4)
            wait_for(lambda: RESERVE not in board("20")["content"] and SPARE in board("21")["content"],
                     "stopping one share removed that character from the Discord board")
            wait_for_broker()
            row = wait_for(lambda: row_with(hwnd, BOARD_ROWS, "#forever-party"), "linked channel row")
            click(hwnd, row + 3)
            confirmation = wait_for(lambda: owned_window(process, "Unlink channel"), "unlink asks for confirmation")
            click(confirmation, 6)
            wait_for(lambda: not row_with(hwnd, BOARD_ROWS, "#forever-party"), "unlinked a channel without disconnecting the other")
            assert query("SELECT discord_channel_id FROM device_channel_links") == [("21",)]
            pending = code("21", "xp-link")
            confirmation = interact("21", "pc-links")
            assert "stops sync on every PC" in confirmation["content"]
            buttons = confirmation["components"][0]["components"]
            assert [(button["custom_id"], button["label"], button["style"]) for button in buttons] == [
                ("xp:revoke-confirm", "Disconnect all PCs", 4)]
            assert query("SELECT COUNT(*) FROM linked_devices") == [(1,)]
            assert query("SELECT COUNT(*) FROM pairing_codes") == [(1,)]
            assert "disconnected" in interact("21", "revoke-confirm")["content"]
            wait_for(lambda: not credentials[0].exists(), "Setup cleared the device link revoked in Discord")
            assert query("SELECT COUNT(*) FROM linked_devices") == [(0,)]
            assert query("SELECT COUNT(*) FROM pairing_codes") == [(0,)]
            assert_code_rejected(pending)
            assert SPARE in board("21")["content"]
            checkpoint("Remove updated the board, Unlink removed only the selected PC channel link, and Discord revoked the PC and its unused code.")
        finally:
            close(process, hwnd)


def main():
    parser = argparse.ArgumentParser(description="Test Forever XP Setup with isolated files and a mock API")
    parser.add_argument("exe", nargs="?", type=Path, help="Optional path to an alternate native Setup EXE")
    parser.add_argument("--arch", default="x64", choices=("x64", "x86"), help="Use the x64 or x86 release")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--headless", action="store_true", help="Run privately without publishing to the viewer")
    mode.add_argument("--manual", action="store_true", help="Open mock Setup for manual testing on the caller's desktop")
    mode.add_argument("--integration", nargs=3, help=argparse.SUPPRESS)
    args = parser.parse_args()
    project = Path(__file__).resolve().parents[1]
    executable = (args.exe or project / "dist" / f"setup-win-{args.arch}" / "forever-xp-setup.exe").resolve(strict=True)
    stage = project / ".build" / "forever-xp-qa"
    if stage.resolve() != stage:
        raise ValueError("The QA output must remain inside this workspace.")
    stage.mkdir(parents=True, exist_ok=True)

    if args.integration:
        run_integration(executable, stage, *args.integration)
        print("PASS: native Setup, Go service, Discord broker, and SQLite integration complete")
        return
    if args.manual:
        run_manual(executable, stage)
        return

    result = f"PASS · {args.arch} Setup QA complete"
    if args.headless:
        run(executable, stage, None)
    else:
        with lock_feed(stage):
            feed = ViewerFeed(stage)
            feed.status(f"Starting {args.arch} Setup on a private desktop")
            try:
                # Start the passive observer on the caller's desktop before entering the test desktop.
                feed.start_viewer()
                run(executable, stage, feed)
            except BaseException as error:
                feed.status(f"FAIL · {args.arch} Setup QA · {error or type(error).__name__}")
                raise
            feed.status(result)
    print(result)


if __name__ == "__main__":
    main()

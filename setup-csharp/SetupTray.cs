namespace ForeverXp.Setup;

internal sealed unsafe class SetupTray(nint window, string title, Action show, Action quit) : IDisposable
{
    private const uint Callback = 0x8002;
    private const uint AddIcon = 0, DeleteIcon = 2, SetIconFocus = 3, SetIconVersion = 4;
    private const uint IconId = 1, ShowItem = 1, QuitItem = 2;
    private readonly uint taskbarCreated = Native.RegisterWindowMessage("TaskbarCreated");
    private bool hidden, iconRequested, iconRegistered, version4;

    internal bool IsHidden => hidden;

    internal void Show()
    {
        hidden = false;
        Native.ShowWindow(window, 9); // SW_RESTORE
        Native.SetForegroundWindow(window);
    }

    internal void Hide()
    {
        hidden = true;
        Native.ShowWindow(window, 0); // SW_HIDE
    }

    internal void SetIconVisible(bool visible)
    {
        iconRequested = visible;
        if (visible && !iconRegistered)
            iconRegistered = RegisterIcon();
        else if (!visible && iconRegistered)
            RemoveIcon();
    }

    internal bool HandleMessage(uint message, nuint parameter, nint details)
    {
        if (taskbarCreated != 0 && message == taskbarCreated)
        {
            // Explorer discards the old icon when the taskbar is recreated.
            iconRegistered = iconRequested && RegisterIcon();
            return true;
        }
        if (message != Callback || !iconRegistered)
            return false;

        uint notification = (uint)details & 0xffff;
        uint id = version4 ? ((uint)details >> 16) : (uint)parameter;
        if (id != IconId)
            return false;
        switch (notification)
        {
            case 0x0400: // NIN_SELECT
            case 0x0401: // NIN_KEYSELECT
            case 0x0202: // WM_LBUTTONUP
            case 0x0203: // WM_LBUTTONDBLCLK
                show();
                break;
            case 0x007B when version4: // WM_CONTEXTMENU
                ShowMenu(unchecked((short)parameter), unchecked((short)(parameter >> 16)));
                break;
            case 0x007B:
            case 0x0205 when !version4: // WM_RBUTTONUP
                if (Native.GetCursorPos(out var point) != 0)
                    ShowMenu(point.X, point.Y);
                break;
        }
        return true;
    }

    private bool RegisterIcon()
    {
        var data = IconData();
        data.Flags = 0x87; // Callback, icon, tooltip and the standard tip in version 4.
        data.Callback = Callback;
        data.Icon = Native.LoadIcon(0, 32512); // Shared system application icon.
        if (data.Icon == 0)
            return false;
        title.AsSpan().CopyTo(new Span<char>(data.Tip, 128));
        if (Native.ShellNotifyIcon(AddIcon, &data) == 0)
            return false;
        data.Version = 4;
        version4 = Native.ShellNotifyIcon(SetIconVersion, &data) != 0;
        return true;
    }

    private void ShowMenu(int x, int y)
    {
        nint menu = Native.CreatePopupMenu();
        if (menu == 0)
            return;
        uint choice;
        try
        {
            if (Native.AppendMenu(menu, 0, ShowItem, "&Show Forever XP") == 0 ||
                Native.AppendMenu(menu, 0, QuitItem, "&Quit Forever XP") == 0)
                return;
            Native.SetForegroundWindow(window);
            const uint returnCommand = 0x0182; // Return command, suppress messages, accept right clicks.
            choice = Native.TrackPopupMenuEx(menu, returnCommand, x, y, window, 0);
            Native.Post(window, 0, 0, 0); // Dismiss the notification menu cleanly.
        }
        finally
        {
            Native.DestroyMenu(menu);
        }
        if (choice == ShowItem)
            show();
        else if (choice == QuitItem)
            quit();
        else
        {
            var data = IconData();
            Native.ShellNotifyIcon(SetIconFocus, &data);
        }
    }

    public void Dispose()
    {
        hidden = false;
        SetIconVisible(false);
    }

    private void RemoveIcon()
    {
        iconRegistered = false;
        var data = IconData();
        Native.ShellNotifyIcon(DeleteIcon, &data);
    }

    private Native.NotifyIconData IconData() => new()
    {
        Size = (uint)sizeof(Native.NotifyIconData),
        Window = window,
        Id = IconId,
    };
}

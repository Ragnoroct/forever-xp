using System.Runtime.InteropServices;

namespace ForeverXp.Setup;

internal static unsafe partial class Native
{
    internal const uint Command = 0x0111, InitDialog = 0x0110, Timer = 0x0113;
    internal const uint Close = 0x0010, Destroy = 0x0002, EndSession = 0x0016, AppCallback = 0x8001;
    internal const uint ComboAddString = 0x0143, ComboGetSelection = 0x0147;
    internal const uint ComboReset = 0x014B, ComboSetSelection = 0x014E, ComboDropWidth = 0x0160;

    [LibraryImport("kernel32.dll", EntryPoint = "GetModuleHandleW")]
    internal static partial nint Module(nint moduleName);

    [LibraryImport("user32.dll", EntryPoint = "DialogBoxIndirectParamW", SetLastError = true)]
    internal static partial nint DialogBox(nint instance, byte* template, nint owner,
        delegate* unmanaged[Stdcall]<nint, uint, nuint, nint, nint> callback, nint data);

    [LibraryImport("user32.dll")]
    internal static partial int EndDialog(nint dialog, nint result);

    [LibraryImport("user32.dll", EntryPoint = "SetDlgItemTextW", StringMarshalling = StringMarshalling.Utf16)]
    internal static partial int SetText(nint dialog, int control, string text);

    [LibraryImport("user32.dll", EntryPoint = "GetDlgItemTextW")]
    internal static partial uint GetText(nint dialog, int control, char* text, int count);

    [LibraryImport("user32.dll")]
    internal static partial nint GetDlgItem(nint dialog, int control);

    [LibraryImport("user32.dll", EntryPoint = "SendDlgItemMessageW")]
    internal static partial nint Send(nint dialog, int control, uint message, nuint first, nint second);

    [LibraryImport("user32.dll", EntryPoint = "SendDlgItemMessageW", StringMarshalling = StringMarshalling.Utf16)]
    internal static partial nint SendText(nint dialog, int control, uint message, nuint first, string text);

    [LibraryImport("user32.dll", EntryPoint = "PostMessageW")]
    internal static partial int Post(nint window, uint msg, nuint first, nint second);

    [LibraryImport("user32.dll")]
    internal static partial int ShowWindow(nint window, int command);

    [LibraryImport("user32.dll")]
    internal static partial int EnableWindow(nint window, int enabled);

    [LibraryImport("user32.dll", EntryPoint = "GetWindowLongW")]
    private static partial int GetWindowLong(nint window, int index);

    internal static void SetControlVisible(nint control, bool visible)
    {
        const int windowStyle = -16, visibleStyle = 0x10000000;
        if (((GetWindowLong(control, windowStyle) & visibleStyle) != 0) != visible)
            ShowWindow(control, visible ? 8 : 0);
    }

    internal static void SetControlEnabled(nint control, bool enabled)
    {
        const int windowStyle = -16, disabledStyle = 0x08000000;
        if (((GetWindowLong(control, windowStyle) & disabledStyle) == 0) != enabled)
            EnableWindow(control, enabled ? 1 : 0);
    }

    internal static void SetTextIfChanged(nint dialog, int control, string text)
    {
        if (text.Length <= 256)
        {
            int capacity = text.Length + 2;
            var buffer = stackalloc char[capacity];
            int length = (int)GetText(dialog, control, buffer, capacity);
            if (new ReadOnlySpan<char>(buffer, length).SequenceEqual(text))
                return;
        }
        SetText(dialog, control, text);
    }

    [LibraryImport("user32.dll")]
    internal static partial nuint SetTimer(nint window, nuint timer, uint milliseconds, nint callback);

    [LibraryImport("user32.dll")]
    internal static partial int KillTimer(nint window, nuint timer);

    [LibraryImport("user32.dll")]
    internal static partial uint GetDpiForWindow(nint window);

    [LibraryImport("user32.dll", EntryPoint = "MessageBoxW", StringMarshalling = StringMarshalling.Utf16)]
    internal static partial int MessageBox(nint owner, string content, string title, uint flags);

    [LibraryImport("user32.dll")]
    internal static partial nint CreatePopupMenu();

    [LibraryImport("user32.dll", EntryPoint = "AppendMenuW", StringMarshalling = StringMarshalling.Utf16)]
    internal static partial int AppendMenu(nint menu, uint flags, nuint item, string caption);

    [LibraryImport("user32.dll")]
    internal static partial int DestroyMenu(nint menu);

    [LibraryImport("user32.dll", EntryPoint = "RegisterWindowMessageW", StringMarshalling = StringMarshalling.Utf16)]
    internal static partial uint RegisterWindowMessage(string name);

    [LibraryImport("user32.dll", EntryPoint = "LoadIconW")]
    internal static partial nint LoadIcon(nint instance, nint resource);

    [LibraryImport("user32.dll")]
    internal static partial int SetForegroundWindow(nint window);

    [LibraryImport("user32.dll")]
    internal static partial int GetCursorPos(out Point point);

    [LibraryImport("user32.dll")]
    internal static partial uint TrackPopupMenuEx(nint menu, uint flags, int x, int y, nint owner, nint parameters);

    [LibraryImport("shell32.dll", EntryPoint = "Shell_NotifyIconW")]
    internal static partial int ShellNotifyIcon(uint operation, NotifyIconData* data);

    [StructLayout(LayoutKind.Sequential)]
    internal struct Point
    {
        internal int X, Y;
    }

    [StructLayout(LayoutKind.Sequential)]
    internal struct NotifyIconData
    {
        internal uint Size;
        internal nint Window;
        internal uint Id, Flags, Callback;
        internal nint Icon;
        internal fixed char Tip[128];
        internal uint State, StateMask;
        internal fixed char Info[256];
        internal uint Version;
        internal fixed char InfoTitle[64];
        internal uint InfoFlags;
        internal Guid GuidItem;
        internal nint BalloonIcon;
    }

    [LibraryImport("ole32.dll")]
    internal static partial int CoInitializeEx(nint reserved, uint flags);

    [LibraryImport("ole32.dll")]
    internal static partial void CoUninitialize();

    [LibraryImport("ole32.dll")]
    private static partial int CoCreateInstance(Guid* classId, nint outer, uint context, Guid* interfaceId, nint* instance);

    [LibraryImport("ole32.dll")]
    private static partial void CoTaskMemFree(nint data);

    internal static string? PickFolder(nint owner)
    {
        var classId = new Guid("dc1c5a9c-e88a-4dde-a5a1-60f82a20aef7");
        var interfaceId = new Guid("d57c7288-d4ad-4768-be02-9d969532d960");
        nint dialog = 0;
        Marshal.ThrowExceptionForHR(CoCreateInstance(&classId, 0, 1, &interfaceId, &dialog));
        var methods = *(nint**)dialog;
        try
        {
            // IFileOpenDialog inherits IFileDialog. Call only the SDK slots used by the picker.
            const uint pickFolders = 0x20 | 0x40 | 0x800;
            Marshal.ThrowExceptionForHR(((delegate* unmanaged[Stdcall]<nint, uint, int>)methods[9])(dialog, pickFolders));
            fixed (char* title = "Choose the WoW Forever folder")
                Marshal.ThrowExceptionForHR(((delegate* unmanaged[Stdcall]<nint, char*, int>)methods[17])(dialog, title));
            var shown = ((delegate* unmanaged[Stdcall]<nint, nint, int>)methods[3])(dialog, owner);
            if (shown == unchecked((int)0x800704C7))
                return null;
            Marshal.ThrowExceptionForHR(shown);
            nint item = 0;
            Marshal.ThrowExceptionForHR(((delegate* unmanaged[Stdcall]<nint, nint*, int>)methods[20])(dialog, &item));
            try
            {
                var getPath = (delegate* unmanaged[Stdcall]<nint, uint, nint*, int>)(*(nint**)item)[5];
                nint path = 0;
                Marshal.ThrowExceptionForHR(getPath(item, 0x80058000, &path));
                try
                {
                    return Marshal.PtrToStringUni(path);
                }
                finally
                {
                    CoTaskMemFree(path);
                }
            }
            finally
            {
                Release(item);
            }
        }
        finally
        {
            Release(dialog);
        }
    }

    private static void Release(nint instance)
    {
        if (instance != 0)
            _ = ((delegate* unmanaged[Stdcall]<nint, uint>)(*(nint**)instance)[2])(instance);
    }
}

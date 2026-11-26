using System.Runtime.InteropServices;

namespace ForeverXp.Setup;

// Keep the native auto-checkbox behavior and draw its label and switch together.
internal static unsafe partial class SetupSwitches
{
    internal static bool Handle(nint dialog, nint details)
    {
        var draw = (CustomDraw*)details;
        if (draw == null || draw->Header.Code != -12 || draw->Stage != 1 || draw->Context == 0 ||
            draw->Header.Id is not (DialogLayout.RunAtStartup or DialogLayout.RunInBackground or DialogLayout.AutoUpdate))
            return false;

        int id = (int)draw->Header.Id;
        var context = draw->Context;
        int saved = SaveDC(context);
        if (saved == 0)
            return false;
        nint smallerFont = 0;
        try
        {
            var bounds = draw->Bounds;
            var dpi = Math.Max(96u, Native.GetDpiForWindow(draw->Header.Window));
            int Scale(int pixels) => (int)((pixels * dpi + 48) / 96);
            bool on = Native.Send(dialog, id, 0x00F0, 0, 0) == 1; // BM_GETCHECK
            bool highContrast = IsHighContrast();
            FillRect(context, in bounds, GetSysColorBrush(15)); // COLOR_BTNFACE

            int trackHeight = Scale(10);
            int trackWidth = Scale(20);
            int left = bounds.Right - trackWidth - 1;
            int top = bounds.Top + (bounds.Bottom - bounds.Top - trackHeight) / 2;
            _ = SelectObject(context, GetStockObject(18)); // DC_BRUSH
            _ = SelectObject(context, GetStockObject(19)); // DC_PEN
            int outlineColor = highContrast ? 18 : 17; // COLOR_BTNTEXT or COLOR_GRAYTEXT
            uint trackColor = GetSysColor(on ? (highContrast ? 13 : 17) : 15);
            if (on && !highContrast && (draw->State & 4) == 0)
                trackColor = 0x00A98760; // Muted blue #6087A9 in Win32 COLORREF order.
            _ = SetDCBrushColor(context, trackColor);
            _ = SetDCPenColor(context, on ? trackColor : GetSysColor(outlineColor));
            _ = RoundRect(context, left, top, left + trackWidth, top + trackHeight, trackHeight, trackHeight);

            int inset = Scale(2);
            int knob = trackHeight - 2 * inset;
            int knobX = on ? left + trackWidth - inset - knob : left + inset;
            uint knobColor = GetSysColor(on ? (highContrast ? 14 : 15) : outlineColor);
            _ = SetDCBrushColor(context, knobColor);
            _ = SetDCPenColor(context, knobColor);
            _ = Ellipse(context, knobX, top + inset, knobX + knob, top + inset + knob);

            var font = Native.Send(dialog, id, 0x0031, 0, 0); // WM_GETFONT
            if (font != 0)
            {
                LogFont caption = default;
                if (!highContrast && GetObject(font, sizeof(LogFont), &caption) != 0)
                {
                    caption.Height = Math.Sign(caption.Height) * ((Math.Abs(caption.Height) * 8 + 4) / 9);
                    smallerFont = CreateFont(&caption);
                }
                _ = SelectObject(context, smallerFont != 0 ? smallerFont : font);
            }
            _ = SetBkMode(context, 1); // TRANSPARENT
            _ = SetTextColor(context, GetSysColor((draw->State & 4) != 0 ? 17 : 18));
            char* label = stackalloc char[80];
            int length = (int)Native.GetText(dialog, id, label, 80);
            var text = bounds;
            text.Right = left - Scale(5);
            var uiState = Native.Send(dialog, id, 0x0129, 0, 0); // WM_QUERYUISTATE
            uint flags = 0x00008026; // DT_RIGHT, DT_SINGLELINE, DT_VCENTER and DT_END_ELLIPSIS.
            if ((uiState & 2) != 0)
                flags |= 0x00100000; // DT_HIDEPREFIX
            _ = DrawText(context, label, length, ref text, flags);
            if ((draw->State & 0x10) != 0 && (uiState & 1) == 0)
                _ = DrawFocusRect(context, in bounds);
        }
        finally
        {
            _ = RestoreDC(context, saved);
            if (smallerFont != 0)
                _ = DeleteObject(smallerFont);
        }

        // Dialog procedures communicate NM_CUSTOMDRAW's result through DWLP_MSGRESULT.
        if (IntPtr.Size == 8)
            _ = SetWindowLongPtr(dialog, 0, 4); // CDRF_SKIPDEFAULT
        else
            _ = SetWindowLong(dialog, 0, 4);
        return true;
    }

    private static bool IsHighContrast()
    {
        var settings = new HighContrast { Size = (uint)sizeof(HighContrast) };
        return SystemParametersInfo(0x0042, settings.Size, ref settings, 0) != 0 && (settings.Flags & 1) != 0;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct Notification { internal nint Window; internal nuint Id; internal int Code; }

    [StructLayout(LayoutKind.Sequential)]
    private struct Rectangle { internal int Left, Top, Right, Bottom; }

    [StructLayout(LayoutKind.Sequential)]
    private struct CustomDraw
    {
        internal Notification Header;
        internal uint Stage;
        internal nint Context;
        internal Rectangle Bounds;
        internal nuint Item;
        internal uint State;
        internal nint Data;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct HighContrast { internal uint Size, Flags; internal nint Scheme; }

    [StructLayout(LayoutKind.Sequential)]
    private struct LogFont
    {
        internal int Height, Width, Escapement, Orientation, Weight;
        internal byte Italic, Underline, StrikeOut, CharSet, OutPrecision, ClipPrecision, Quality, PitchAndFamily;
        internal fixed char FaceName[32];
    }

    [LibraryImport("user32.dll", EntryPoint = "SetWindowLongPtrW")]
    private static partial nint SetWindowLongPtr(nint window, int index, nint value);
    [LibraryImport("user32.dll", EntryPoint = "SetWindowLongW")]
    private static partial int SetWindowLong(nint window, int index, int value);
    [LibraryImport("user32.dll", EntryPoint = "SystemParametersInfoW")]
    private static partial int SystemParametersInfo(uint action, uint param, ref HighContrast settings, uint flags);
    [LibraryImport("user32.dll")]
    private static partial uint GetSysColor(int index);
    [LibraryImport("user32.dll")]
    private static partial nint GetSysColorBrush(int index);
    [LibraryImport("user32.dll")]
    private static partial int FillRect(nint context, in Rectangle bounds, nint brush);
    [LibraryImport("user32.dll", EntryPoint = "DrawTextW")]
    private static partial int DrawText(nint context, char* text, int length, ref Rectangle bounds, uint flags);
    [LibraryImport("user32.dll")]
    private static partial int DrawFocusRect(nint context, in Rectangle bounds);
    [LibraryImport("gdi32.dll")]
    private static partial int SaveDC(nint context);
    [LibraryImport("gdi32.dll")]
    private static partial int RestoreDC(nint context, int index);
    [LibraryImport("gdi32.dll")]
    private static partial nint GetStockObject(int index);
    [LibraryImport("gdi32.dll")]
    private static partial nint SelectObject(nint context, nint value);
    [LibraryImport("gdi32.dll", EntryPoint = "GetObjectW")]
    private static partial int GetObject(nint value, int size, LogFont* font);
    [LibraryImport("gdi32.dll", EntryPoint = "CreateFontIndirectW")]
    private static partial nint CreateFont(LogFont* font);
    [LibraryImport("gdi32.dll")]
    private static partial int DeleteObject(nint value);
    [LibraryImport("gdi32.dll")]
    private static partial uint SetDCBrushColor(nint context, uint color);
    [LibraryImport("gdi32.dll")]
    private static partial uint SetDCPenColor(nint context, uint color);
    [LibraryImport("gdi32.dll")]
    private static partial uint SetTextColor(nint context, uint color);
    [LibraryImport("gdi32.dll")]
    private static partial int SetBkMode(nint context, int mode);
    [LibraryImport("gdi32.dll")]
    private static partial int RoundRect(nint context, int left, int top, int right, int bottom, int width, int height);
    [LibraryImport("gdi32.dll")]
    private static partial int Ellipse(nint context, int left, int top, int right, int bottom);
}

using System.Runtime.InteropServices;
using System.Text;

namespace ForeverXp.Setup;

internal static unsafe partial class SetupClipboard
{
    private const uint UnicodeText = 13;
    private const uint MoveableMemory = 0x0002;

    internal static bool TryCopy(nint hwnd, string text, bool fixture)
    {
        if (fixture && Environment.GetEnvironmentVariable("FOREVER_XP_QA_CAPTURE_CLIPBOARD") == "1")
            return TryCapture(text);

        if (hwnd == 0)
            return false;
        nint memory = GlobalAlloc(MoveableMemory, checked(((nuint)text.Length + 1) * sizeof(char)));
        if (memory == 0)
            return false;
        try
        {
            nint buffer = GlobalLock(memory);
            if (buffer == 0)
                return false;
            text.AsSpan().CopyTo(new Span<char>((char*)buffer, text.Length));
            ((char*)buffer)[text.Length] = '\0';
            GlobalUnlock(memory);

            if (OpenClipboard(hwnd) == 0)
                return false;
            try
            {
                if (EmptyClipboard() == 0 || SetClipboardData(UnicodeText, memory) == 0)
                    return false;
                memory = 0; // Windows owns the allocation after SetClipboardData succeeds.
                return true;
            }
            finally
            {
                CloseClipboard();
            }
        }
        finally
        {
            if (memory != 0)
                GlobalFree(memory);
        }
    }

    private static bool TryCapture(string text)
    {
        var profile = Environment.GetEnvironmentVariable("LOCALAPPDATA");
        if (string.IsNullOrEmpty(profile))
            return false;
        try
        {
            var folder = Path.Combine(profile, "ForeverXP");
            Directory.CreateDirectory(folder);
            WowFiles.WriteAtomically(Path.Combine(folder, "doctor-report.txt"), Encoding.UTF8.GetBytes(text));
            return true;
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException)
        {
            return false;
        }
    }

    [LibraryImport("kernel32.dll")]
    private static partial nint GlobalAlloc(uint flags, nuint bytes);

    [LibraryImport("kernel32.dll")]
    private static partial nint GlobalLock(nint memory);

    [LibraryImport("kernel32.dll")]
    private static partial int GlobalUnlock(nint memory);

    [LibraryImport("kernel32.dll")]
    private static partial nint GlobalFree(nint memory);

    [LibraryImport("user32.dll")]
    private static partial int OpenClipboard(nint hwnd);

    [LibraryImport("user32.dll")]
    private static partial int EmptyClipboard();

    [LibraryImport("user32.dll")]
    private static partial nint SetClipboardData(uint format, nint memory);

    [LibraryImport("user32.dll")]
    private static partial int CloseClipboard();
}

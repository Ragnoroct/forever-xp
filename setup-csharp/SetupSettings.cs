using Microsoft.Win32;
using System.Security;
using System.Text;

namespace ForeverXp.Setup;

internal sealed class SetupSettings
{
    private const string RunKey = @"Software\Microsoft\Windows\CurrentVersion\Run";
    private const string RunName = "ForeverXPSetup";
    private const string StartupApprovedKey = @"Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run";
    private readonly string? path;
    private readonly bool fixture;

    internal SetupSettings(bool fixture, bool startup = false)
    {
        this.fixture = fixture;
        var profile = Environment.GetEnvironmentVariable("LOCALAPPDATA");
        if (!string.IsNullOrEmpty(profile))
            path = Path.Combine(profile, "ForeverXP",
                fixture ? "setup-fixture-settings.txt" : "setup-settings.txt");
        bool? savedStartup = path is null ? null : ReadPreferences(path);
        if (fixture)
        {
            RunAtStartup = savedStartup ?? true;
            return;
        }

        try
        {
            using var key = Registry.CurrentUser.OpenSubKey(RunKey);
            var registered = key?.GetValue(RunName) as string;
            bool blocked = StartupDisabledByWindows();
            RunAtStartup = !blocked && registered is { Length: > 0 } &&
                string.Equals(registered, StartupCommand(), StringComparison.OrdinalIgnoreCase);

            if (!startup && path is not null && savedStartup is null)
            {
                if (!blocked && string.IsNullOrEmpty(registered))
                {
                    WriteStartupRegistration(true);
                    RunAtStartup = true;
                }
                // Remember enrollment after registration so a failed write can be retried.
                SavePreferences(RunAtStartup, AutoUpdate, RunInBackground, ShowTrayIcon);
            }
        }
        catch (Exception error) when (IsPreferenceError(error))
        {
            // Preferences and startup registration must never prevent sync.
        }
    }

    internal bool RunAtStartup { get; private set; }
    internal bool AutoUpdate { get; private set; } = true;
    internal bool RunInBackground { get; private set; } = true;
    internal bool ShowTrayIcon { get; private set; } = true;
    internal bool IsFixture => fixture;
    internal bool IsolatedQa => fixture && Environment.GetEnvironmentVariable("FOREVER_XP_QA_PROFILE") == "1";

    internal bool AllowsFolder(string folder)
    {
        if (!IsolatedQa)
            return true;
        var profile = Environment.GetEnvironmentVariable("LOCALAPPDATA");
        return !string.IsNullOrEmpty(profile) && folder.StartsWith(
            Path.TrimEndingDirectorySeparator(Path.GetFullPath(profile)) + Path.DirectorySeparatorChar,
            StringComparison.OrdinalIgnoreCase);
    }

    internal void SetRunAtStartup(bool enabled)
    {
        if (!fixture)
            WriteStartupRegistration(enabled);

        bool blocked = enabled && !fixture && StartupDisabledByWindows();
        if (!fixture)
            RunAtStartup = enabled && !blocked;
        SavePreferences(enabled, AutoUpdate, RunInBackground, ShowTrayIcon);
        if (fixture)
            RunAtStartup = enabled;
        if (blocked)
            throw new IOException("Enable Forever XP Setup under Windows Settings > Apps > Startup.");
    }

    internal void SetAutoUpdate(bool enabled)
    {
        SavePreferences(RunAtStartup, enabled, RunInBackground, ShowTrayIcon);
        AutoUpdate = enabled;
    }

    internal void SetRunInBackground(bool enabled)
    {
        SavePreferences(RunAtStartup, AutoUpdate, enabled, ShowTrayIcon);
        RunInBackground = enabled;
    }

    internal void SetShowTrayIcon(bool enabled)
    {
        SavePreferences(RunAtStartup, AutoUpdate, RunInBackground, enabled);
        ShowTrayIcon = enabled;
    }

    private static string StartupCommand()
    {
        var executable = Environment.ProcessPath ?? throw new IOException("Could not find the Setup executable.");
        return $"\"{executable}\" --startup";
    }

    private static void WriteStartupRegistration(bool enabled)
    {
        if (enabled)
        {
            var command = StartupCommand();
            if (command.Length > 260)
                throw new IOException("Move Setup to a shorter folder path to run it at startup.");
            using var key = Registry.CurrentUser.CreateSubKey(RunKey);
            key.SetValue(RunName, command, RegistryValueKind.String);
        }
        else
        {
            using var key = Registry.CurrentUser.OpenSubKey(RunKey, writable: true);
            key?.DeleteValue(RunName, throwOnMissingValue: false);
        }
    }

    private static bool StartupDisabledByWindows()
    {
        // Leave Explorer's startup approval value under Windows' control.
        using var key = Registry.CurrentUser.OpenSubKey(StartupApprovedKey);
        return key?.GetValue(RunName) is byte[] approval && approval.Length == 12 && approval[0] is 3 or 7;
    }

    private bool? ReadPreferences(string preferencePath)
    {
        try
        {
            using var stream = File.OpenRead(preferencePath);
            if (stream.Length > 4096)
                return false;
            // Old settings stored startup only in the Run key. Treat those profiles as configured.
            bool startup = false;
            using var reader = new StreamReader(stream);
            while (reader.ReadLine() is { } line)
            {
                switch (line)
                {
                    case "run_at_startup=1":
                        startup = true;
                        break;
                    case "run_at_startup=0":
                        startup = false;
                        break;
                    case "auto_update=1":
                        AutoUpdate = true;
                        break;
                    case "auto_update=0":
                        AutoUpdate = false;
                        break;
                    case "run_in_background=1":
                        RunInBackground = true;
                        break;
                    case "run_in_background=0":
                        RunInBackground = false;
                        break;
                    case "show_tray_icon=1":
                        ShowTrayIcon = true;
                        break;
                    case "show_tray_icon=0":
                        ShowTrayIcon = false;
                        break;
                }
            }
            return startup;
        }
        catch (Exception error) when (error is FileNotFoundException or DirectoryNotFoundException)
        {
            return null;
        }
        catch (Exception error) when (IsPreferenceError(error))
        {
            return false;
        }
    }

    private static bool IsPreferenceError(Exception error) =>
        error is IOException or UnauthorizedAccessException or SecurityException;

    private void SavePreferences(bool startup, bool autoUpdate, bool background, bool trayIcon)
    {
        if (path is null)
            throw new IOException("Windows user profile is unavailable.");
        var text = $"run_at_startup={(startup ? 1 : 0)}\nauto_update={(autoUpdate ? 1 : 0)}\n" +
            $"run_in_background={(background ? 1 : 0)}\nshow_tray_icon={(trayIcon ? 1 : 0)}\n";
        Directory.CreateDirectory(Path.GetDirectoryName(path)!);
        WowFiles.WriteAtomically(path, Encoding.UTF8.GetBytes(text));
    }
}

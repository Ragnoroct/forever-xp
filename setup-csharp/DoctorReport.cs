using System.Runtime.InteropServices;

namespace ForeverXp.Setup;

internal static class DoctorReport
{
    internal static string Create(string? folder, TrackerInfo? tracker, ServerStatus? server, bool accountLinked,
        int linkedChannels, bool sharingConfigured, bool syncUnavailable, SetupSettings settings)
    {
        var serverState = server?.Connection switch
        {
            ServerConnection.Connected when server?.ChannelLinking == false => "Connected, server update needed for channel linking",
            ServerConnection.Connected when syncUnavailable => "Connected, sync is retrying",
            ServerConnection.Connected => "Connected",
            ServerConnection.LinkRequired => "Link a channel to check the server",
            ServerConnection.Incompatible => "Incompatible API",
            ServerConnection.Unavailable => "Unavailable",
            _ => "Checking",
        };
        var version = Version.TryParse(server?.Version, out var parsed) && parsed.Build >= 0 ? $" · {parsed.ToString(3)}" : "";
        var trackerState = tracker switch
        {
            null => "Checking",
            { Message: "Tracker installed" } when tracker.InstalledVersion == tracker.BundledVersion => $"Installed {tracker.BundledVersion}",
            _ => $"{tracker.Message} · installed {tracker.InstalledVersion ?? "none"} · bundled {tracker.BundledVersion}",
        };

        return string.Join(Environment.NewLine,
            "Forever XP Doctor",
            $"Setup {Program.Version} · Windows {Environment.OSVersion.Version} · {RuntimeInformation.ProcessArchitecture}",
            $"WoW folder · {DescribeFolder(folder)}",
            $"Tracker · {trackerState}",
            $"Server · {serverState}{version}",
            accountLinked ? $"Discord · Linked, {linkedChannels} channel{(linkedChannels == 1 ? "" : "s")}" : "Discord · Not linked",
            sharingConfigured ? "Character sharing · Configured" : "Character sharing · No assignment",
            $"Start with Windows · {State(settings.RunAtStartup)}",
            $"Run in background · {State(settings.RunInBackground)}",
            $"Auto-update · {State(settings.AutoUpdate)}",
            $"Show tray icon · {State(settings.ShowTrayIcon)}");
    }

    private static string DescribeFolder(string? folder)
    {
        if (string.IsNullOrEmpty(folder))
            return "Not found";
        // Keep names, home folders, and network shares out of the text copied for support.
        if (folder.Length >= 3 && char.IsAsciiLetter(folder[0]) && folder[1] == ':' && folder[2] is '\\' or '/')
            return $"Found on {char.ToUpperInvariant(folder[0])}:";
        return "Found";
    }

    private static string State(bool enabled) => enabled ? "On" : "Off";
}

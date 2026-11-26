using System.ComponentModel;
using System.Diagnostics;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Text.RegularExpressions;
using Microsoft.Win32;
using Microsoft.Win32.SafeHandles;

namespace ForeverXp.Setup;

internal sealed record TrackerInfo(string Action, string Message, string BundledVersion, string? InstalledVersion);

internal sealed class TrackerUpdateDeferredException() : IOException("Addon update ready. Close WoW Forever to apply it.");

internal static partial class WowFiles
{
    private const string AddonName = "ForeverXPTracker";
    private const string TocName = AddonName + ".toc";
    private const string ScriptName = "Tracker.lua";
    private static readonly Lazy<TrackerBundle> Bundle = new(() =>
    {
        byte[] toc = Resource(TocName);
        return new(toc, Resource(ScriptName), ParseVersion(Encoding.UTF8.GetString(toc)));
    });

    private sealed record TrackerBundle(byte[] Toc, byte[] Script, Version Version);
    private enum TrackerChange { Manual, Upgrade, InitialInstall }

    internal static string? ResolveRoot(string path)
    {
        if (!Path.IsPathFullyQualified(path))
            return null;
        try
        {
            string root = Path.TrimEndingDirectorySeparator(Path.GetFullPath(path));
            if (!string.Equals(Path.GetFileName(root), "_forever_", StringComparison.OrdinalIgnoreCase))
                root = Path.Combine(root, "_forever_");
            return File.Exists(Path.Combine(root, "Wow.exe")) || File.Exists(Path.Combine(root, "Wow-64.exe"))
                ? root : null;
        }
        catch (Exception error) when (error is ArgumentException or NotSupportedException or IOException)
        {
            return null;
        }
    }

    internal static string? FindRoot(bool autoDiscover = true)
    {
        string? preference = FolderPreference();
        if (preference is not null)
        {
            try
            {
                if (ResolveRoot(File.ReadAllText(preference).Trim()) is string saved)
                    return saved;
            }
            catch (Exception error) when (error is IOException or UnauthorizedAccessException) { }
        }

        if (!autoDiscover)
            return null;
        var candidates = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        try
        {
            foreach (string? directory in RunningWowFolders())
                if (directory is not null && ResolveRoot(directory) is string root &&
                    string.Equals(root, directory, StringComparison.OrdinalIgnoreCase))
                    candidates.Add(root);
        }
        catch (Win32Exception) { }
        if (candidates.Count > 0)
            return candidates.Count == 1 ? candidates.Single() : null;

        const string key = @"SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\World of Warcraft";
        foreach (RegistryView view in new[] { RegistryView.Registry32, RegistryView.Registry64 })
        {
            try
            {
                using RegistryKey hive = RegistryKey.OpenBaseKey(RegistryHive.LocalMachine, view);
                using RegistryKey? install = hive.OpenSubKey(key);
                if (install?.GetValue("InstallLocation") is string folder && ResolveRoot(folder.Trim()) is string root)
                    candidates.Add(root);
            }
            catch (Exception error) when (error is IOException or UnauthorizedAccessException or System.Security.SecurityException) { }
        }
        string[] locations = ["", "Games", "Program Files (x86)", "Program Files"];
        for (char drive = 'A'; drive <= 'Z'; drive++)
        {
            foreach (string location in locations)
                if (ResolveRoot(Path.Combine($"{drive}:\\", location, "World of Warcraft")) is string root)
                    candidates.Add(root);
        }
        return candidates.Count == 1 ? candidates.Single() : null;
    }

    internal static void RememberRoot(string root)
    {
        string path = FolderPreference() ?? throw new IOException("Windows user profile is unavailable.");
        Directory.CreateDirectory(Path.GetDirectoryName(path)!);
        WriteAtomically(path, Encoding.UTF8.GetBytes(root));
    }

    internal static TrackerInfo Status(string? root)
    {
        TrackerBundle bundle = Bundle.Value;
        string version = bundle.Version.ToString();
        if (string.IsNullOrEmpty(root))
            return new("", "Choose your WoW folder first.", version, null);

        string target = TrackerDirectory(root);
        string? installedLabel = null;
        try
        {
            FileAttributes? attributes = Attributes(target);
            if (attributes is null)
                return new("&Install tracker", "Tracker needs installation", version, null);
            if (!IsManagedDirectory(attributes.Value))
                return new("", "Installed tracker is unrecognized", version, null);

            byte[] toc = File.ReadAllBytes(Path.Combine(target, TocName));
            Version installed = ReadManagedVersion(toc);
            installedLabel = installed.ToString();
            if (installed < bundle.Version)
                return new("&Update tracker", "Tracker update available", version, installedLabel);
            if (installed == bundle.Version &&
                (!toc.AsSpan().SequenceEqual(bundle.Toc) || !ReadScript(target).AsSpan().SequenceEqual(bundle.Script)))
                return new("&Repair tracker", "Tracker files need repair", version, installedLabel);
            return new("", "Tracker installed", version, installedLabel);
        }
        catch (Exception error) when (error is InvalidDataException or FileNotFoundException)
        {
            return new("", "Installed tracker is unrecognized", version, null);
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException)
        {
            return new("", "Couldn’t verify tracker files", version, installedLabel);
        }
    }

    internal static string Install(string root) => ApplyTracker(root, TrackerChange.Manual)!;

    internal static string? UpdateIfOutdated(string root) => ApplyTracker(root, TrackerChange.Upgrade);

    internal static string? InstallIfMissing(string root) => ApplyTracker(root, TrackerChange.InitialInstall);

    private static string? ApplyTracker(string root, TrackerChange change)
    {
        root = ResolveRoot(root) ?? throw new IOException("Choose a folder containing WoW Forever first.");
        string target = TrackerDirectory(root);
        string mutexName = @"Local\ForeverXPTracker-" + HashPath(target);
        using var installation = new Mutex(false, mutexName);
        try
        {
            if (!installation.WaitOne(TimeSpan.FromSeconds(5)))
                throw new IOException("Another Forever XP installation is in progress. Try again shortly.");
        }
        catch (AbandonedMutexException) { }

        try
        {
            bool running = RunningWowFolders().Any(directory =>
                directory is null || string.Equals(directory, root, StringComparison.OrdinalIgnoreCase));
            return InstallTracker(target, running, change);
        }
        finally
        {
            installation.ReleaseMutex();
        }
    }

    private static string? InstallTracker(string target, bool running, TrackerChange change)
    {
        TrackerBundle bundle = Bundle.Value;
        FileAttributes? attributes = Attributes(target);
        if (attributes is null)
        {
            if (change == TrackerChange.Upgrade)
                return null;
            string parent = Path.GetDirectoryName(target)!;
            Directory.CreateDirectory(parent);
            string stage = Directory.CreateDirectory(Path.Combine(parent, ".forever-xp-" + Guid.NewGuid().ToString("N"))).FullName;
            try
            {
                File.WriteAllBytes(Path.Combine(stage, ScriptName), bundle.Script);
                File.WriteAllBytes(Path.Combine(stage, TocName), bundle.Toc);
                Directory.Move(stage, target);
            }
            finally
            {
                if (Directory.Exists(stage))
                {
                    File.Delete(Path.Combine(stage, ScriptName));
                    File.Delete(Path.Combine(stage, TocName));
                    Directory.Delete(stage);
                }
            }
            string reloadHint = running ? " Try /reload. If Forever XP Tracker is missing from AddOns, restart WoW once." : "";
            return $"Installed addon {bundle.Version}." + reloadHint;
        }

        if (change == TrackerChange.InitialInstall)
            return null;
        if (!IsManagedDirectory(attributes.Value))
            throw new IOException("The existing Forever XP Tracker path is not a standard addon directory.");
        string tocPath = Path.Combine(target, TocName);
        byte[] installedToc;
        try { installedToc = File.ReadAllBytes(tocPath); }
        catch (FileNotFoundException error) { throw new IOException("The existing addon could not be identified.", error); }
        Version installed = ReadManagedVersion(installedToc);
        if (change == TrackerChange.Upgrade && installed >= bundle.Version)
            return null;
        if (installed > bundle.Version)
            return $"Kept newer addon {installed}.";

        byte[]? previousScript = ReadScript(target);
        if (installedToc.AsSpan().SequenceEqual(bundle.Toc) && previousScript.AsSpan().SequenceEqual(bundle.Script))
            return $"Addon {bundle.Version} is current.";
        if (running && (previousScript is null || LoadPlan(installedToc) != LoadPlan(bundle.Toc)))
            throw new TrackerUpdateDeferredException();

        // Publish Lua before publishing its version. A subsequent run can repair an interrupted update.
        WriteAtomically(Path.Combine(target, ScriptName), bundle.Script);
        WriteAtomically(tocPath, bundle.Toc);
        return $"Updated addon to {bundle.Version}." + (running ? " Use /reload to load the update." : "");
    }

    internal static void WriteAtomically(string path, ReadOnlySpan<byte> contents)
    {
        string temporary = Path.Combine(Path.GetDirectoryName(path)!, ".forever-xp-" + Guid.NewGuid().ToString("N"));
        bool created = false;
        try
        {
            using (var file = new FileStream(temporary, FileMode.CreateNew, FileAccess.Write, FileShare.None))
            {
                created = true;
                file.Write(contents);
                file.Flush(flushToDisk: true);
            }
            File.Move(temporary, path, overwrite: true);
        }
        finally
        {
            if (created)
                File.Delete(temporary);
        }
    }

    internal static string HashPath(string path)
    {
        // Go lowercases each rune using its simple Unicode mapping, including capital I with dot.
        string key = path.Replace('\\', '/').Replace('\u0130', 'I').ToLowerInvariant();
        return Convert.ToHexStringLower(SHA256.HashData(Encoding.UTF8.GetBytes(key)));
    }

    private static string? FolderPreference()
    {
        string? profile = Environment.GetEnvironmentVariable("LOCALAPPDATA");
        return string.IsNullOrEmpty(profile) ? null : Path.Combine(profile, "ForeverXP", "wow-folder.txt");
    }

    private static string TrackerDirectory(string root) => Path.Combine(root, "Interface", "AddOns", AddonName);

    private static bool IsManagedDirectory(FileAttributes attributes) =>
        (attributes & (FileAttributes.Directory | FileAttributes.ReparsePoint)) == FileAttributes.Directory;

    private static FileAttributes? Attributes(string path)
    {
        try { return File.GetAttributes(path); }
        catch (Exception error) when (error is FileNotFoundException or DirectoryNotFoundException) { return null; }
    }

    private static byte[]? ReadScript(string target)
    {
        try { return File.ReadAllBytes(Path.Combine(target, ScriptName)); }
        catch (FileNotFoundException) { return null; }
    }

    private static byte[] Resource(string name)
    {
        using Stream stream = typeof(WowFiles).Assembly.GetManifestResourceStream(name)
            ?? throw new InvalidDataException($"Bundled tracker resource {name} is unavailable.");
        using var result = new MemoryStream();
        stream.CopyTo(result);
        return result.ToArray();
    }

    private static Version ReadManagedVersion(byte[] toc)
    {
        string text = NormalizeToc(toc);
        if (!text.Contains("\n## X-ForeverXPTracker: managed\n", StringComparison.Ordinal))
            throw new InvalidDataException("The existing addon lacks the Forever XP ownership marker.");
        return ParseVersion(text);
    }

    private static string NormalizeToc(byte[] toc) => Encoding.UTF8.GetString(toc).Replace("\r\n", "\n", StringComparison.Ordinal);
    private static string LoadPlan(byte[] toc) => ReloadMetadata().Replace(NormalizeToc(toc), "");

    private static Version ParseVersion(string toc)
    {
        Match version = TocVersion().Match(toc);
        if (!version.Success || !Version.TryParse(version.Groups[1].Value, out Version? parsed))
            throw new InvalidDataException("Expected a three-part tracker version in the addon TOC.");
        return parsed;
    }

    private static List<string?> RunningWowFolders()
    {
        var folders = new List<string?>();
        foreach (string image in new[] { "Wow", "Wow-64" })
        {
            foreach (Process process in Process.GetProcessesByName(image))
            {
                using (process)
                    folders.Add(ProcessFolder(process.Id));
            }
        }
        return folders;
    }

    private static unsafe string? ProcessFolder(int processId)
    {
        using SafeProcessHandle process = OpenProcess(0x1000, false, processId);
        if (process.IsInvalid)
            return null;
        Span<char> path = stackalloc char[32768];
        uint length = (uint)path.Length;
        fixed (char* buffer = path)
            return QueryProcessPath(process, 0, buffer, ref length) ? Path.GetDirectoryName(new string(path[..(int)length])) : null;
    }

    [GeneratedRegex(@"(?m)^## Version: ([0-9]+\.[0-9]+\.[0-9]+)\r?$")]
    private static partial Regex TocVersion();

    [GeneratedRegex(@"(?m)^## (Version|Notes):[^\n]*\n?")]
    private static partial Regex ReloadMetadata();

    [LibraryImport("kernel32.dll")]
    private static partial SafeProcessHandle OpenProcess(uint access, [MarshalAs(UnmanagedType.Bool)] bool inherit, int processId);

    [LibraryImport("kernel32.dll", EntryPoint = "QueryFullProcessImageNameW")]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static unsafe partial bool QueryProcessPath(SafeProcessHandle process, uint flags, char* name, ref uint size);
}

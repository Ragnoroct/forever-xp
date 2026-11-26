using System.Globalization;
using System.Runtime.InteropServices;
using System.Text;
using System.Text.RegularExpressions;
using Microsoft.Win32.SafeHandles;

namespace ForeverXp.Setup;

internal sealed record SavedCharacter(string GameKey, string Name, string Ruleset, long SavedAt,
    int Level, int Xp, int MaxXp, string AddonVersion, string CaptureEvent)
{
    internal string Label => $"{(Ruleset.Length == 0 ? "Pending" : Ruleset)} | {Name}";
}

internal static partial class WowFiles
{
    private const int SaveLimit = 4096;
    private const long MaximumUnixSeconds = 253402300799;
    private static readonly UTF8Encoding StrictUtf8 = new(false, true);
    private static readonly EnumerationOptions ProfileOptions = new()
    {
        IgnoreInaccessible = true,
        AttributesToSkip = FileAttributes.ReparsePoint,
    };

    internal static IReadOnlyList<SavedCharacter> ReadCharacters(string? root)
    {
        if (string.IsNullOrEmpty(root))
            return [];

        var saves = new Dictionary<string, SavedCharacter>();
        string accountRoot = Path.Combine(root, "WTF", "Account");
        foreach (string account in Directories(accountRoot))
        foreach (string realm in Directories(account))
        foreach (string character in Directories(realm))
        {
            string path = Path.Combine(character, "SavedVariables", AddonName + ".lua");
            string key = HashPath(Path.GetRelativePath(accountRoot, path));
            SavedCharacter? saved = ReadSnapshot(path, key);
            if (saved is not null && (!saves.TryGetValue(key, out SavedCharacter? prior) || saved.SavedAt > prior.SavedAt))
                saves[key] = saved;
        }
        return saves.Values.ToArray();
    }

    private static string[] Directories(string path)
    {
        try { return Directory.GetDirectories(path, "*", ProfileOptions).Order(StringComparer.Ordinal).ToArray(); }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException) { return []; }
    }

    private static SavedCharacter? ReadSnapshot(string path, string key)
    {
        const FileShare share = FileShare.ReadWrite | FileShare.Delete;
        try
        {
            using var file = new FileStream(path, FileMode.Open, FileAccess.Read, share);
            if (!ReadFileStamp(file.SafeFileHandle, out FileStamp before) || before.SizeHigh != 0 || before.SizeLow > SaveLimit)
                return null;

            Span<byte> bytes = stackalloc byte[(int)before.SizeLow];
            file.ReadExactly(bytes);
            if (file.ReadByte() != -1)
                return null;

            // WoW can replace a save by renaming it while the old handle remains open.
            using SafeFileHandle current = File.OpenHandle(path, FileMode.Open, FileAccess.Read, share);
            if (!ReadFileStamp(current, out FileStamp after) || !before.Matches(after))
                return null;

            return ParseSnapshot(StrictUtf8.GetString(bytes).TrimStart('\ufeff').Trim(), key);
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException or FormatException or DecoderFallbackException)
        {
            return null;
        }
    }

    private static SavedCharacter? ParseSnapshot(string contents, string key)
    {
        Match record = SnapshotRecord().Match(contents);
        if (!record.Success)
            return null;

        string ruleset = "", version = "", capture = "";
        string suffix = record.Groups[7].Value;
        switch (record.Groups[1].Value)
        {
            case "1" when suffix.Length != 0:
                return null;
            case "2":
                Match fxp2 = SnapshotRuleset().Match(suffix);
                if (!fxp2.Success)
                    return null;
                ruleset = fxp2.Groups[1].Value;
                break;
            case "3":
                Match fxp3 = SnapshotMetadata().Match(suffix);
                if (!fxp3.Success)
                    return null;
                ruleset = fxp3.Groups[1].Value;
                version = fxp3.Groups[2].Value;
                capture = fxp3.Groups[3].Value;
                break;
        }

        if (!long.TryParse(record.Groups[2].ValueSpan, NumberStyles.None, CultureInfo.InvariantCulture, out long savedAt) ||
            !ReadInteger(record.Groups[3], out int level) || !ReadInteger(record.Groups[4], out int xp) ||
            !ReadInteger(record.Groups[5], out int maxXp) || savedAt <= 0 || savedAt > MaximumUnixSeconds ||
            level <= 0 || (maxXp > 0 && xp > maxXp))
            return null;

        string name = StrictUtf8.GetString(Convert.FromHexString(record.Groups[6].ValueSpan));
        return name.Any(char.IsControl) ? null : new(key, name, ruleset, savedAt, level, xp, maxXp, version, capture);
    }

    private static bool ReadInteger(Group field, out int value) =>
        int.TryParse(field.ValueSpan, NumberStyles.None, CultureInfo.InvariantCulture, out value);

    [GeneratedRegex("\\AForeverXPTrackerSnapshot\\s*=\\s*\"FXP([123])\\|([0-9]+)\\|([0-9]+)\\|([0-9]+)\\|([0-9]+)\\|([0-9a-f]+)([^\"\\r\\n]*)\"\\z")]
    private static partial Regex SnapshotRecord();

    private const string Ruleset = @"(PVE|PVP|RP|RP-PVP|HARDCORE)";
    [GeneratedRegex(@"\A\|" + Ruleset + @"\z")]
    private static partial Regex SnapshotRuleset();

    [GeneratedRegex(@"\A\|" + Ruleset + @"?\|([0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9})\|(PLAYER_[A-Z_]{1,32})\z")]
    private static partial Regex SnapshotMetadata();

    [StructLayout(LayoutKind.Sequential)]
    private struct FileStamp
    {
        public uint Attributes, CreationLow, CreationHigh, AccessLow, AccessHigh;
        public uint WriteLow, WriteHigh, Volume, SizeHigh, SizeLow, Links, IndexHigh, IndexLow;

        internal readonly bool Matches(FileStamp other) =>
            Volume == other.Volume && IndexHigh == other.IndexHigh && IndexLow == other.IndexLow &&
            WriteHigh == other.WriteHigh && WriteLow == other.WriteLow && SizeHigh == other.SizeHigh && SizeLow == other.SizeLow;
    }

    [LibraryImport("kernel32.dll", EntryPoint = "GetFileInformationByHandle")]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static partial bool ReadFileStamp(SafeFileHandle file, out FileStamp information);
}

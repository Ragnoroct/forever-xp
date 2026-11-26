using System.Text;

namespace ForeverXp.Setup;

internal sealed class SharingOrder
{
    private const int MaxFileBytes = 256 * 1024;
    private readonly string? path;
    private string[] boards = [], characters = [];

    internal SharingOrder(string? path)
    {
        this.path = path;
        if (path is null)
            return;

        try
        {
            using var input = File.OpenRead(path);
            if (input.Length > MaxFileBytes)
                return;
            using var reader = new StreamReader(input);
            boards = reader.ReadLine()?.Split('\t', StringSplitOptions.RemoveEmptyEntries) ?? [];
            characters = reader.ReadLine()?.Split('\t', StringSplitOptions.RemoveEmptyEntries) ?? [];
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException)
        {
            // A missing or unreadable preference uses the order supplied by the API.
        }
    }

    internal T[] Apply<T>(IReadOnlyList<T> items, Func<T, string> id, bool isChannels)
    {
        var ids = isChannels ? boards : characters;
        var ranks = new Dictionary<string, int>(ids.Length, StringComparer.Ordinal);
        for (int i = 0; i < ids.Length; i++)
            ranks.TryAdd(ids[i], i);
        return items.OrderBy(item => ranks.GetValueOrDefault(id(item), int.MaxValue)).ToArray();
    }

    internal bool Save(bool isChannels, IEnumerable<string> orderedIds)
    {
        var ids = orderedIds.ToArray();
        if (ids.Any(id => id.AsSpan().IndexOfAny("\t\r\n") >= 0))
            return false;
        if (isChannels)
            boards = ids;
        else
            characters = ids;
        if (path is null)
            return false;

        try
        {
            string text = $"{string.Join('\t', boards)}\n{string.Join('\t', characters)}\n";
            byte[] bytes = Encoding.UTF8.GetBytes(text);
            if (bytes.Length > MaxFileBytes)
                return false;
            Directory.CreateDirectory(Path.GetDirectoryName(path)!);
            WowFiles.WriteAtomically(path, bytes);
            return true;
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException)
        {
            return false;
        }
    }
}

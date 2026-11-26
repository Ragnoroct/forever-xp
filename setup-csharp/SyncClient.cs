using System.Net;
using System.Net.Http.Headers;
using System.Net.Http.Json;
using System.Net.Sockets;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using System.Text.Json.Serialization;
using System.Text.Json.Serialization.Metadata;

namespace ForeverXp.Setup;

internal sealed record Link(
    [property: JsonPropertyName("device_token")] string Token,
    [property: JsonPropertyName("discord_username")] string Name)
{
    public override string ToString() => Name;
}

internal sealed record Channel(
    [property: JsonPropertyName("channel_id")] string Id,
    [property: JsonPropertyName("name")] string Name,
    [property: JsonPropertyName("primary_character_id")] string? PrimaryCharacterId);

internal sealed record LinkedChannel(
    [property: JsonPropertyName("channel_id")] string Id,
    [property: JsonPropertyName("name")] string Name,
    [property: JsonPropertyName("available")] bool Available);

internal sealed record Choice(string Id, string Name, string? ChannelId = null);
internal sealed record SyncResult(IReadOnlyList<Choice> Characters, string Status);
internal sealed record ChannelLink(Link Identity, string ChannelId);

internal enum ServerConnection { Connected, LinkRequired, Incompatible, Unavailable }
internal sealed record ServerStatus(ServerConnection Connection, string? Version, bool ChannelLinking = false,
    bool CharacterReplacement = false);

internal sealed class LinkRejectedException() : Exception("Forever XP rejected the code or device credential.");
internal sealed class ChannelLinkForbiddenException() : Exception("This code could not link a board for this Discord account.");
internal sealed class ChannelAssignmentConflictException() : Exception("Link the character’s current board before changing its sharing.");

internal sealed partial class SyncClient : IDisposable
{
    private const int CredentialLimit = 4 * 1024;
    private const int ApiVersion = 1;
    private static readonly ServerStatus ServerUnavailable = new(ServerConnection.Unavailable, null);
    private readonly string origin;
    private readonly HttpClient http;
    private readonly SemaphoreSlim syncGate = new(1, 1);
    private SyncState? syncState;

    private sealed class SyncState(string token)
    {
        public string Token { get; } = token;
        public CatalogItem[] Catalog { get; set; } = [];
        public Dictionary<string, (string Id, SavedCharacter Save)> Sent { get; } = new(StringComparer.Ordinal);
    }

    public SyncClient(string origin)
    {
        this.origin = ValidateOrigin(origin);
        http = new HttpClient(new SocketsHttpHandler { AllowAutoRedirect = false, UseCookies = false })
        {
            BaseAddress = new Uri(this.origin + "/api/v1/"),
            Timeout = TimeSpan.FromSeconds(5),
            MaxResponseContentBufferSize = 256 * 1024,
        };
    }

    private static string ValidateOrigin(string address)
    {
        if (address.EndsWith('/'))
            address = address[..^1];
        int schemeEnd = address.IndexOf("://", StringComparison.Ordinal);
        if (schemeEnd <= 0 || address.Any(char.IsWhiteSpace) ||
            !Uri.TryCreate(address, UriKind.Absolute, out var uri) || uri.Host.Length == 0)
            throw new ArgumentException("Invalid Forever XP server address.");

        string authority = address[(schemeEnd + 3)..];
        if (authority.AsSpan().IndexOfAny("/\\@?#") >= 0)
            throw new ArgumentException("Invalid Forever XP server address.");
        if (uri.Scheme != Uri.UriSchemeHttps &&
            (uri.Scheme != Uri.UriSchemeHttp || !IsLiteralLoopback(authority)))
            throw new ArgumentException("Forever XP requires HTTPS for a remote server.");

        // Go lowercases the scheme and strips the trailing slash. Preserve the authority text for its DPAPI filename.
        return uri.Scheme + "://" + authority;
    }

    private static bool IsLiteralLoopback(string authority)
    {
        string host = authority.StartsWith('[')
            ? authority[1..authority.IndexOf(']')]
            : authority.Split(':', 2)[0];
        if (!IPAddress.TryParse(host, out var address))
            return false;
        if (address.AddressFamily == AddressFamily.InterNetwork && address.ToString() != host)
            return false;
        return IPAddress.IsLoopback(address.IsIPv4MappedToIPv6 ? address.MapToIPv4() : address);
    }

    public async Task<ServerStatus> PollServerAsync(Link? link, CancellationToken cancellationToken)
    {
        try
        {
            using var request = DeviceRequest(HttpMethod.Get, "status", link);
            using var response = await http.SendAsync(request, cancellationToken).ConfigureAwait(false);
            if (response.StatusCode == HttpStatusCode.NotFound && response.Headers.CacheControl?.NoStore == true &&
                (await response.Content.ReadAsByteArrayAsync(cancellationToken).ConfigureAwait(false)).Length == 0)
                return new(ServerConnection.LinkRequired, null);
            if (response.StatusCode is HttpStatusCode.NotFound or HttpStatusCode.MethodNotAllowed)
                return await ProbeLegacyServerAsync(cancellationToken).ConfigureAwait(false);
            if (!response.IsSuccessStatusCode || !HasMediaType(response.Content, "application/json"))
                return ServerUnavailable;

            var status = await response.Content.ReadFromJsonAsync(SyncJson.Default.ServerStatusReply, cancellationToken)
                .ConfigureAwait(false);
            if (status is null || status.Service != "forever-xp" || status.ApiVersion < 1)
                return ServerUnavailable;

            string? version = Version.TryParse(status.Version, out var parsed) && parsed is { Build: >= 0, Revision: -1 }
                ? parsed.ToString() : null;
            var connection = status.ApiVersion == ApiVersion ? ServerConnection.Connected : ServerConnection.Incompatible;
            bool channelLinking = connection == ServerConnection.Connected && status.ChannelLinking;
            return new(connection, version, channelLinking, channelLinking && status.CharacterReplacement);
        }
        catch (OperationCanceledException) when (!cancellationToken.IsCancellationRequested)
        {
            return ServerUnavailable;
        }
        catch (Exception error) when (error is HttpRequestException or IOException or JsonException or InvalidOperationException)
        {
            return ServerUnavailable;
        }
    }

    private async Task<ServerStatus> ProbeLegacyServerAsync(CancellationToken cancellationToken)
    {
        // Early v1 servers did not implement channels. Require the current legacy channel route and its auth response.
        using var response = await http.GetAsync("channels", cancellationToken).ConfigureAwait(false);
        if (response.StatusCode == HttpStatusCode.Unauthorized && HasMediaType(response.Content, "text/plain") &&
            await response.Content.ReadAsStringAsync(cancellationToken).ConfigureAwait(false) == "Link this PC first\n")
            return new(ServerConnection.Connected, null);
        return ServerUnavailable;
    }

    private static bool HasMediaType(HttpContent content, string mediaType) =>
        string.Equals(content.Headers.ContentType?.MediaType, mediaType, StringComparison.OrdinalIgnoreCase);

    public async Task<ChannelLink> LinkChannelAsync(string code, Link? existing, CancellationToken cancellationToken)
    {
        try
        {
            var reply = await ReadAsync(HttpMethod.Post, "channel-links", existing, SyncJson.Default.ChannelLinkReply,
                cancellationToken, JsonContent.Create(new PairRequest(code), SyncJson.Default.PairRequest)).ConfigureAwait(false);
            var identity = new Link(reply.Token, reply.Name);
            if (!ValidLink(identity) || string.IsNullOrEmpty(reply.ChannelId) || (existing is not null && existing.Token != reply.Token))
                throw new InvalidDataException("Forever XP returned an invalid channel link.");
            ResetSyncState();
            return new(identity, reply.ChannelId);
        }
        catch (HttpRequestException error) when (error.StatusCode == HttpStatusCode.Forbidden)
        {
            throw new ChannelLinkForbiddenException();
        }
    }

    public async Task<IReadOnlyList<Channel>> ChannelsAsync(Link link, CancellationToken cancellationToken) =>
        await ReadAsync(HttpMethod.Get, "channels", link, SyncJson.Default.ChannelArray, cancellationToken)
            .ConfigureAwait(false);

    public async Task<IReadOnlyList<LinkedChannel>> LinkedChannelsAsync(Link link, CancellationToken cancellationToken) =>
        await ReadAsync(HttpMethod.Get, "channel-links", link, SyncJson.Default.LinkedChannelArray, cancellationToken)
            .ConfigureAwait(false);

    public async Task UnlinkChannelAsync(Link link, string channelId, CancellationToken cancellationToken)
    {
        using var response = await SendAsync(HttpMethod.Delete, $"channel-links/{PathSegment(channelId)}", link,
            cancellationToken).ConfigureAwait(false);
        ResetSyncState();
    }

    public async Task SetAssignmentAsync(Link link, string characterId, string? channelId,
        CancellationToken cancellationToken, string? replacementId = null, string? expectedChannelId = null)
    {
        try
        {
            using var response = await SendAsync(HttpMethod.Put, $"characters/{PathSegment(characterId)}/channel", link,
                cancellationToken, JsonContent.Create(new ChannelAssignmentRequest(channelId, replacementId, expectedChannelId),
                    SyncJson.Default.ChannelAssignmentRequest))
                .ConfigureAwait(false);
        }
        catch (HttpRequestException error) when (error.StatusCode == HttpStatusCode.Conflict)
        {
            throw new ChannelAssignmentConflictException();
        }
    }

    public void ResetSyncState() => Volatile.Write(ref syncState, null);

    public async Task<SyncResult> SyncAsync(Link link, IReadOnlyList<SavedCharacter> characters,
        CancellationToken cancellationToken)
    {
        await syncGate.WaitAsync(cancellationToken).ConfigureAwait(false);
        try
        {
            var state = Volatile.Read(ref syncState);
            if (state is null || state.Token != link.Token)
            {
                var replacement = new SyncState(link.Token);
                Interlocked.CompareExchange(ref syncState, replacement, state);
                state = replacement;
            }
            return await SyncCoreAsync(link, characters, state, cancellationToken).ConfigureAwait(false);
        }
        finally
        {
            syncGate.Release();
        }
    }

    private async Task<SyncResult> SyncCoreAsync(Link link, IReadOnlyList<SavedCharacter> characters,
        SyncState state, CancellationToken cancellationToken)
    {
        if (characters.Count == 0)
            return new([], "Log in to WoW and type /reload to save your character.");

        CatalogItem[] catalog = characters.Select(character => new CatalogItem(character.GameKey, character.Name)).ToArray();
        if (!state.Catalog.AsSpan().SequenceEqual(catalog))
        {
            foreach (var batch in catalog.Chunk(100))
            {
                using var response = await SendAsync(HttpMethod.Put, "characters", link, cancellationToken,
                    JsonContent.Create(batch, SyncJson.Default.CatalogItemArray)).ConfigureAwait(false);
            }
            state.Catalog = catalog;
        }

        var selections = await ReadAsync(HttpMethod.Get, "characters", link, SyncJson.Default.ServerCharacterArray,
            cancellationToken).ConfigureAwait(false);
        var saves = characters.ToDictionary(character => character.GameKey, StringComparer.Ordinal);
        var choices = new List<Choice>();
        SavedCharacter? latest = null;
        foreach (var choice in selections)
        {
            if (choice is null || string.IsNullOrEmpty(choice.GameKey) || string.IsNullOrEmpty(choice.Id))
                continue;
            if (!saves.TryGetValue(choice.GameKey, out var saved))
            {
                state.Sent.Remove(choice.GameKey);
                continue;
            }
            choices.Add(new(choice.Id, saved.Label, choice.ChannelId));
            if (!choice.Tracking)
            {
                state.Sent.Remove(choice.GameKey);
                continue;
            }

            if (!state.Sent.TryGetValue(choice.GameKey, out var sent) || sent != (choice.Id, saved))
            {
                var snapshot = new SnapshotRequest(saved.SavedAt, saved.Level, saved.Xp, saved.MaxXp,
                    EmptyAsNull(saved.AddonVersion), EmptyAsNull(saved.CaptureEvent), Program.Version);
                try
                {
                    using var response = await SendAsync(HttpMethod.Put, $"characters/{PathSegment(choice.Id)}/snapshot",
                        link, cancellationToken, JsonContent.Create(snapshot, SyncJson.Default.SnapshotRequest))
                        .ConfigureAwait(false);
                }
                catch (HttpRequestException error) when (error.StatusCode == HttpStatusCode.Forbidden)
                {
                    state.Sent.Remove(choice.GameKey);
                    continue; // A board can become unavailable between the catalog and snapshot requests.
                }
                state.Sent[choice.GameKey] = (choice.Id, saved);
            }
            if (latest is null || saved.SavedAt > latest.SavedAt)
                latest = saved;
        }

        return latest is null
            ? new(choices, "Share a saved character with a linked Discord board.")
            : new(choices, $"Synced level {latest.Level} · WoW saved {DateTimeOffset.FromUnixTimeSeconds(latest.SavedAt).ToLocalTime():h:mm tt}");
    }

    private static string? EmptyAsNull(string value) => string.IsNullOrEmpty(value) ? null : value;

    private static string PathSegment(string value) =>
        value is "" or "." or ".." ? throw new InvalidDataException("Forever XP returned an invalid ID.") : Uri.EscapeDataString(value);

    private async Task<T> ReadAsync<T>(HttpMethod method, string route, Link? link, JsonTypeInfo<T> type,
        CancellationToken cancellationToken, HttpContent? content = null) where T : class
    {
        using var response = await SendAsync(method, route, link, cancellationToken, content).ConfigureAwait(false);
        return await response.Content.ReadFromJsonAsync(type, cancellationToken).ConfigureAwait(false)
            ?? throw new InvalidDataException("Forever XP returned an empty response.");
    }

    private async Task<HttpResponseMessage> SendAsync(HttpMethod method, string route, Link? link,
        CancellationToken cancellationToken, HttpContent? content = null)
    {
        using var request = DeviceRequest(method, route, link);
        request.Content = content;

        // Buffering enforces the response bound and HTTP timeout for both headers and body.
        var response = await http.SendAsync(request, cancellationToken).ConfigureAwait(false);
        if (response.IsSuccessStatusCode)
            return response;
        var status = response.StatusCode;
        response.Dispose();
        if (status == HttpStatusCode.Unauthorized ||
            (status == HttpStatusCode.NotFound && method == HttpMethod.Post && route == "channel-links"))
            throw new LinkRejectedException();
        throw new HttpRequestException($"Forever XP server returned HTTP {(int)status}.", null, status);
    }

    private static HttpRequestMessage DeviceRequest(HttpMethod method, string route, Link? link)
    {
        var request = new HttpRequestMessage(method, route);
        if (link is not null)
            request.Headers.Authorization = new AuthenticationHeaderValue("Bearer", link.Token);
        return request;
    }

    public Link? ReadLink()
    {
        byte[] encrypted;
        try
        {
            using var stream = new FileStream(CredentialPath, FileMode.Open, FileAccess.Read, FileShare.Read | FileShare.Delete);
            long length = stream.Length;
            if (length is <= 0 or > CredentialLimit)
                throw new InvalidDataException("Invalid saved device credential.");
            encrypted = new byte[(int)length];
            stream.ReadExactly(encrypted);
        }
        catch (FileNotFoundException) { return null; }
        catch (DirectoryNotFoundException) { return null; }

        byte[] plain = DeviceProtection.Transform(encrypted, encrypt: false);
        try
        {
            var link = JsonSerializer.Deserialize(plain, SyncJson.Default.Link);
            return link is not null && ValidLink(link) ? link : throw new InvalidDataException("Invalid saved device credential.");
        }
        finally
        {
            CryptographicOperations.ZeroMemory(plain);
        }
    }

    public void SaveLink(Link link)
    {
        if (!ValidLink(link))
            throw new InvalidDataException("Invalid saved device credential.");
        string path = CredentialPath;
        byte[] plain = JsonSerializer.SerializeToUtf8Bytes(link, SyncJson.Default.Link);
        try
        {
            byte[] protectedData = DeviceProtection.Transform(plain, encrypt: true);
            Directory.CreateDirectory(Path.GetDirectoryName(path)!);
            WowFiles.WriteAtomically(path, protectedData);
        }
        finally
        {
            CryptographicOperations.ZeroMemory(plain);
        }
    }

    public void ForgetLink()
    {
        ResetSyncState();
        try { File.Delete(CredentialPath); }
        catch (IOException) { }
        catch (UnauthorizedAccessException) { }
    }

    internal SharingOrder CreateSharingOrder() => new(ProfileFile("sharing-order", "txt"));

    private string CredentialPath => ProfileFile("device", "bin") ?? throw new IOException("Windows user profile is unavailable.");

    private string? ProfileFile(string name, string extension)
    {
        string? root = Environment.GetEnvironmentVariable("LOCALAPPDATA");
        if (string.IsNullOrEmpty(root))
            return null;
        string key = Convert.ToHexStringLower(SHA256.HashData(Encoding.UTF8.GetBytes(origin)).AsSpan(0, 8));
        return Path.Combine(root, "ForeverXP", $"{name}-{key}.{extension}");
    }

    private static bool ValidLink(Link link) => link.Token is { Length: 43 } &&
        link.Token.All(character => char.IsAsciiLetterOrDigit(character) || character is '-' or '_') &&
        !string.IsNullOrEmpty(link.Name);

    public void Dispose() => http.Dispose();

    private static unsafe partial class DeviceProtection
    {
        private const uint UiForbidden = 1;

        [StructLayout(LayoutKind.Sequential)]
        private struct DataBlob
        {
            public uint Size;
            public byte* Data;
        }

        [LibraryImport("crypt32.dll", SetLastError = true)]
        private static partial int CryptProtectData(ref DataBlob input, nint description, nint entropy,
            nint reserved, nint prompt, uint flags, out DataBlob output);

        [LibraryImport("crypt32.dll", SetLastError = true)]
        private static partial int CryptUnprotectData(ref DataBlob input, nint description, nint entropy,
            nint reserved, nint prompt, uint flags, out DataBlob output);

        [LibraryImport("kernel32.dll")]
        private static partial nint LocalFree(nint memory);

        public static byte[] Transform(ReadOnlySpan<byte> content, bool encrypt)
        {
            if (content.Length is <= 0 or > CredentialLimit)
                throw new InvalidDataException("Invalid saved device credential.");

            fixed (byte* data = content)
            {
                var input = new DataBlob { Size = (uint)content.Length, Data = data };
                int result = encrypt
                    ? CryptProtectData(ref input, 0, 0, 0, 0, UiForbidden, out var output)
                    : CryptUnprotectData(ref input, 0, 0, 0, 0, UiForbidden, out output);
                if (result == 0)
                    throw new CryptographicException(Marshal.GetLastPInvokeError());

                try
                {
                    if (output.Size is 0 or > CredentialLimit || output.Data == null)
                        throw new InvalidDataException("Invalid saved device credential.");
                    return new ReadOnlySpan<byte>(output.Data, (int)output.Size).ToArray();
                }
                finally
                {
                    if (!encrypt && output.Data != null && output.Size <= int.MaxValue)
                        CryptographicOperations.ZeroMemory(new Span<byte>(output.Data, (int)output.Size));
                    LocalFree((nint)output.Data);
                }
            }
        }
    }
}

internal sealed record PairRequest([property: JsonPropertyName("code")] string Code);

internal sealed record ChannelLinkReply(
    [property: JsonPropertyName("device_token")] string Token,
    [property: JsonPropertyName("discord_username")] string Name,
    [property: JsonPropertyName("channel_id")] string ChannelId);

internal sealed record ServerStatusReply(
    [property: JsonPropertyName("service")] string? Service,
    [property: JsonPropertyName("server_version")] string? Version,
    [property: JsonPropertyName("api_version")] int ApiVersion,
    [property: JsonPropertyName("channel_linking")] bool ChannelLinking,
    [property: JsonPropertyName("character_replacement")] bool CharacterReplacement);

internal sealed record CatalogItem(
    [property: JsonPropertyName("game_key")] string GameKey,
    [property: JsonPropertyName("display_name")] string Name);

internal sealed record ServerCharacter(
    [property: JsonPropertyName("character_id")] string Id,
    [property: JsonPropertyName("game_key")] string GameKey,
    [property: JsonPropertyName("tracking")] bool Tracking,
    [property: JsonPropertyName("channel_id")] string? ChannelId);

internal sealed record ChannelAssignmentRequest(
    [property: JsonPropertyName("channel_id"), JsonIgnore(Condition = JsonIgnoreCondition.Never)] string? ChannelId,
    [property: JsonPropertyName("replace_with_character_id")] string? ReplacementId,
    [property: JsonPropertyName("expected_channel_id")] string? ExpectedChannelId);

internal sealed record SnapshotRequest(
    [property: JsonPropertyName("saved_at")] long SavedAt,
    [property: JsonPropertyName("level")] int Level,
    [property: JsonPropertyName("xp")] int Xp,
    [property: JsonPropertyName("max_xp")] int MaxXp,
    [property: JsonPropertyName("addon_version")] string? AddonVersion,
    [property: JsonPropertyName("capture_event")] string? CaptureEvent,
    [property: JsonPropertyName("client_version")] string ClientVersion);

[JsonSourceGenerationOptions(DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull)]
[JsonSerializable(typeof(Link))]
[JsonSerializable(typeof(Channel[]))]
[JsonSerializable(typeof(LinkedChannel[]))]
[JsonSerializable(typeof(PairRequest))]
[JsonSerializable(typeof(ChannelLinkReply))]
[JsonSerializable(typeof(ServerStatusReply))]
[JsonSerializable(typeof(CatalogItem[]))]
[JsonSerializable(typeof(ServerCharacter[]))]
[JsonSerializable(typeof(ChannelAssignmentRequest))]
[JsonSerializable(typeof(SnapshotRequest))]
internal sealed partial class SyncJson : JsonSerializerContext;

using System.Net;
using System.Net.Http.Json;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text.Json.Serialization;

namespace ForeverXp.Setup;

internal sealed record SetupUpdateCandidate(Version Version, string AssetName, long Size, string Sha256);

internal sealed class SetupUpdateFeed : IDisposable
{
    private const long MaxAssetSize = 64 * 1024 * 1024;
    private const int MaxRedirects = 3;
    private static readonly Version InstalledVersion = Version.Parse(Program.Version);
    private readonly string repository;
    private readonly string? assetName;
    private readonly HttpClient http;

    public SetupUpdateFeed(string repository, HttpMessageHandler? transport = null)
    {
        if (!ValidRepository(repository))
            throw new ArgumentException("Use a GitHub repository in OWNER/REPO form.", nameof(repository));
        this.repository = repository;
        assetName = RuntimeInformation.ProcessArchitecture switch
        {
            Architecture.X64 => "forever-xp-setup-win-x64.exe",
            Architecture.X86 => "forever-xp-setup-win-x86.exe",
            Architecture.Arm64 => "forever-xp-setup-win-arm64.exe",
            _ => null,
        };
        http = new HttpClient(transport ?? new SocketsHttpHandler { AllowAutoRedirect = false, UseCookies = false })
        {
            Timeout = TimeSpan.FromSeconds(15),
            MaxResponseContentBufferSize = 512 * 1024,
        };
        http.DefaultRequestHeaders.UserAgent.ParseAdd($"forever-xp-setup/{Program.Version}");
    }

    private static bool ValidRepository(string repository) => repository.Split('/') is [var owner, var name] &&
        owner.Length is > 0 and <= 39 && char.IsAsciiLetterOrDigit(owner[0]) && char.IsAsciiLetterOrDigit(owner[^1]) &&
        owner.All(character => char.IsAsciiLetterOrDigit(character) || character == '-') &&
        name.Length is > 0 and <= 100 && name is not "." and not ".." &&
        name.All(character => char.IsAsciiLetterOrDigit(character) || character is '-' or '_' or '.');

    public async Task<SetupUpdateCandidate?> CheckAsync(CancellationToken cancellationToken)
    {
        if (assetName is null)
            return null;

        using var request = new HttpRequestMessage(HttpMethod.Get,
            $"https://api.github.com/repos/{repository}/releases/latest");
        request.Headers.Accept.ParseAdd("application/vnd.github+json");
        request.Headers.Add("X-GitHub-Api-Version", "2026-03-10");
        using var response = await http.SendAsync(request, cancellationToken).ConfigureAwait(false);
        if (response.StatusCode == HttpStatusCode.NotFound)
            return null;
        response.EnsureSuccessStatusCode();

        var release = await response.Content.ReadFromJsonAsync(ReleaseJson.Default.GitHubRelease, cancellationToken)
            .ConfigureAwait(false);
        if (release is null || release.Draft || release.Prerelease || release.Tag is not { Length: > 1 } tag ||
            tag[0] != 'v' || !Version.TryParse(tag.AsSpan(1), out var version) || version <= InstalledVersion ||
            version.Build < 0 || version.Revision != -1 || tag != $"v{version}")
            return null;

        var assets = release.Assets?.Where(asset => asset?.Name == assetName).ToArray();
        if (assets is not [var asset] || asset.State != "uploaded" || asset.Size is <= 0 or > MaxAssetSize ||
            asset.Digest is not { Length: 71 } digest || !digest.StartsWith("sha256:", StringComparison.Ordinal) ||
            !ValidHash(digest.AsSpan(7)))
            return null;

        return new(version, assetName, asset.Size, digest[7..].ToLowerInvariant());
    }

    public async Task StageAsync(SetupUpdateCandidate candidate, string stagePath, CancellationToken cancellationToken)
    {
        if (candidate.AssetName != assetName || candidate.Version <= InstalledVersion || candidate.Version.Build < 0 ||
            candidate.Version.Revision != -1 || candidate.Size is <= 0 or > MaxAssetSize || !ValidHash(candidate.Sha256))
            throw new InvalidDataException("Invalid Forever XP update candidate.");

        using var timeout = CancellationTokenSource.CreateLinkedTokenSource(cancellationToken);
        timeout.CancelAfter(TimeSpan.FromMinutes(2));
        var token = timeout.Token;
        using var response = await OpenAssetAsync(candidate, token).ConfigureAwait(false);
        if (response.Content.Headers.ContentLength is long length && length != candidate.Size)
            throw new InvalidDataException("Setup update download has the wrong size.");

        bool created = false;
        try
        {
            await using var source = await response.Content.ReadAsStreamAsync(token).ConfigureAwait(false);
            await using var destination = new FileStream(stagePath, new FileStreamOptions
            {
                Mode = FileMode.CreateNew,
                Access = FileAccess.Write,
                Share = FileShare.None,
                Options = FileOptions.Asynchronous | FileOptions.SequentialScan,
            });
            created = true;
            using var hash = IncrementalHash.CreateHash(HashAlgorithmName.SHA256);
            byte[] buffer = new byte[64 * 1024];
            long size = 0;
            while (true)
            {
                int count = await source.ReadAsync(buffer, token).ConfigureAwait(false);
                if (count == 0)
                    break;
                size += count;
                if (size > candidate.Size)
                    throw new InvalidDataException("Setup update download has the wrong size.");
                hash.AppendData(buffer, 0, count);
                await destination.WriteAsync(buffer.AsMemory(0, count), token).ConfigureAwait(false);
            }
            if (size != candidate.Size || !hash.GetHashAndReset().AsSpan().SequenceEqual(Convert.FromHexString(candidate.Sha256)))
                throw new InvalidDataException("Setup update download failed its size or SHA-256 check.");
            await destination.FlushAsync(token).ConfigureAwait(false);
        }
        catch
        {
            if (created)
            {
                try { File.Delete(stagePath); }
                catch (IOException) { }
                catch (UnauthorizedAccessException) { }
            }
            throw;
        }
    }

    private async Task<HttpResponseMessage> OpenAssetAsync(SetupUpdateCandidate candidate, CancellationToken cancellationToken)
    {
        var address = new Uri($"https://github.com/{repository}/releases/download/v{candidate.Version}/{candidate.AssetName}");
        for (int redirects = 0; redirects <= MaxRedirects; redirects++)
        {
            var response = await http.GetAsync(address, HttpCompletionOption.ResponseHeadersRead, cancellationToken)
                .ConfigureAwait(false);
            if (response.StatusCode == HttpStatusCode.OK)
                return response;

            using (response)
            {
                var target = response.Headers.Location;
                if (redirects == MaxRedirects || response.StatusCode is not (HttpStatusCode.Moved or HttpStatusCode.Found or
                    HttpStatusCode.SeeOther or HttpStatusCode.TemporaryRedirect or HttpStatusCode.PermanentRedirect) ||
                    target is null || !TrustedAssetRedirect(target))
                    throw new HttpRequestException($"GitHub release download returned HTTP {(int)response.StatusCode} without a usable asset.");
                address = target;
            }
        }
        throw new InvalidDataException("GitHub release download did not return an asset.");
    }

    private static bool TrustedAssetRedirect(Uri target) => target.IsAbsoluteUri &&
        target.Scheme == Uri.UriSchemeHttps && target.IsDefaultPort && target.UserInfo.Length == 0 &&
        target.Fragment.Length == 0 && target.IdnHost is "release-assets.githubusercontent.com" or "objects.githubusercontent.com" &&
        target.AbsolutePath.StartsWith("/github-production-release-asset", StringComparison.Ordinal);

    private static bool ValidHash(ReadOnlySpan<char> hash) => hash.Length == 64 &&
        hash.IndexOfAnyExcept("0123456789abcdefABCDEF") == -1;

    public void Dispose() => http.Dispose();
}

internal sealed record GitHubRelease(
    [property: JsonPropertyName("tag_name")] string? Tag,
    [property: JsonPropertyName("draft")] bool Draft,
    [property: JsonPropertyName("prerelease")] bool Prerelease,
    [property: JsonPropertyName("assets")] GitHubAsset[]? Assets);

internal sealed record GitHubAsset(
    [property: JsonPropertyName("name")] string? Name,
    [property: JsonPropertyName("state")] string? State,
    [property: JsonPropertyName("size")] long Size,
    [property: JsonPropertyName("digest")] string? Digest);

[JsonSerializable(typeof(GitHubRelease))]
internal sealed partial class ReleaseJson : JsonSerializerContext;

using System.Diagnostics;
using System.Globalization;
using System.Reflection.PortableExecutable;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;

namespace ForeverXp.Setup;

internal static class SetupUpgrade
{
    private const string AppName = "forever-xp-setup";
    private const long MaxExecutableBytes = 64 * 1024 * 1024;
    private static string ExecutablePath => Path.GetFullPath(Environment.ProcessPath
        ?? throw new IOException("Could not locate the Setup executable."));

    internal static string StagingDirectory => Path.Combine(
        Environment.GetEnvironmentVariable("LOCALAPPDATA") is { Length: > 0 } profile
            ? Path.GetFullPath(profile) : throw new IOException("Windows user profile is unavailable."),
        "ForeverXP", "Updates");

    internal static uint ActivationMessage => Native.RegisterWindowMessage($"ForeverXP.Setup.Show.{PathKey(ExecutablePath)}");

    internal static SetupLock? EnterInstance() => SetupLock.Acquire(LockName(ExecutablePath), 0);

    internal static void ShowExistingInstance()
    {
        uint message = ActivationMessage;
        if (message != 0)
            Native.Post(0xffff, message, 0, 0); // The path-specific message reaches the existing dialog.
    }

    internal static void Schedule(string path, Version version, string sha256, bool startHidden, bool restart = true)
    {
        var stage = LocalStage(path);
        var target = ExecutablePath;
        var running = Version.Parse(Program.Version);
        using var candidate = OpenExecutable(stage);
        using var original = OpenExecutable(target);
        VerifyCandidate(candidate, original, version, running, sha256);
        if (FailedRecently(target, sha256))
            throw new IOException("Setup is keeping the current version after a recent failed update.");

        var ticket = Guid.NewGuid().ToString("N");
        using var ready = new EventWaitHandle(false, EventResetMode.AutoReset, TicketName(ticket, "Ready"));
        using var proceed = new EventWaitHandle(false, EventResetMode.AutoReset, TicketName(ticket, "Proceed"));
        using var parent = Process.GetCurrentProcess();
        string helper = Path.Combine(StagingDirectory, $"apply-{ticket}.exe");
        CopyExecutable(original, helper);
        try
        {
            using var helperFile = OpenExecutable(helper);
            using var worker = Start(helper, ["--apply-update", parent.Id.ToString(CultureInfo.InvariantCulture),
                parent.StartTime.ToUniversalTime().Ticks.ToString(CultureInfo.InvariantCulture), stage,
                version.ToString(3), sha256, ticket, restart ? "restart" : "replace", startHidden ? "hidden" : "visible"]);
            if (!ready.WaitOne(5000))
                throw new IOException("Setup could not prepare the update. It will keep running at the current version.");
            proceed.Set();
        }
        catch
        {
            TryDelete(helper);
            throw;
        }
    }

    internal static int RunHelper(string[] args)
    {
        try
        {
            if (args is not ["--apply-update", var id, var ticks, var path, var release, var hash, var ticket, var action, var mode] ||
                !int.TryParse(id, NumberStyles.None, CultureInfo.InvariantCulture, out int pid) || pid <= 0 ||
                !long.TryParse(ticks, NumberStyles.None, CultureInfo.InvariantCulture, out long started) ||
                !Version.TryParse(release, out var version) || !Guid.TryParseExact(ticket, "N", out _) ||
                action is not ("restart" or "replace") || mode is not ("hidden" or "visible"))
                return 1;

            string helper = LocalStage(ExecutablePath);
            if (Path.GetFileName(helper) != $"apply-{ticket}.exe")
                return 1;
            using var ready = EventWaitHandle.OpenExisting(TicketName(ticket, "Ready"));
            using var proceed = EventWaitHandle.OpenExisting(TicketName(ticket, "Proceed"));
            using var parent = Process.GetProcessById(pid);
            if (parent.Id == Environment.ProcessId || parent.StartTime.ToUniversalTime().Ticks != started)
                return 1;
            var target = Path.GetFullPath(parent.MainModule?.FileName ?? throw new IOException("The running Setup path is unavailable."));
            if (Path.GetDirectoryName(target)!.Equals(StagingDirectory, StringComparison.OrdinalIgnoreCase))
                return 1;
            using var update = SetupLock.Acquire($"Local\\ForeverXP.Setup.Update.{PathKey(target)}", 0);
            if (update is null)
                return 1;

            var stage = LocalStage(path);
            var incoming = $"{target}.update-{ticket}";
            var backup = $"{target}.previous-{ticket}";
            var restartArgs = mode == "hidden" ? new[] { "--startup" } : [];
            bool accepted = false;
            bool prepared = false;
            bool swapAttempted = false;
            byte[]? originalHash = null;
            try
            {
                using (var original = OpenExecutable(target))
                using (var copy = OpenExecutable(helper))
                using (var candidate = OpenExecutable(stage))
                {
                    originalHash = Hash(original);
                    if (!Same(originalHash, Hash(copy)))
                        return 1;
                    VerifyCandidate(candidate, original, version, Version.Parse(Program.Version), hash);
                    CopyExecutable(candidate, incoming);
                    prepared = true;
                }

                ready.Set();
                if (!proceed.WaitOne(6000) || !parent.WaitForExit(30_000))
                    return 1;
                accepted = true;

                using (var running = SetupLock.Acquire(LockName(target), 2000))
                {
                    if (running is null)
                        return 1;
                    // ReplaceFile requires exclusive access to the incoming file.
                    using var original = OpenExecutable(target, FileShare.Read | FileShare.Delete);
                    if (!Same(originalHash, Hash(original)))
                        return 1;
                    using (var candidate = OpenExecutable(incoming))
                    {
                        if (!Same(Convert.FromHexString(hash), Hash(candidate)))
                            throw new InvalidDataException("Setup update changed before replacement.");
                    }
                    if (File.Exists(backup))
                        return 1;
                    swapAttempted = true;
                    File.Replace(incoming, target, backup);
                }

                if (action == "restart")
                {
                    using var updated = Start(target, restartArgs);
                    if (updated.WaitForExit(1500) && updated.ExitCode != 0)
                        throw new IOException("The updated Setup stopped during startup.");
                }
                TryDelete(backup);
                TryDelete(stage);
                return 0;
            }
            catch (Exception) when (accepted)
            {
                RecordFailure(target, hash);
                try
                {
                    using var running = SetupLock.Acquire(LockName(target), 2000);
                    if (running is null)
                        return 1;
                    if (swapAttempted && File.Exists(backup))
                    {
                        if (File.Exists(target))
                            File.Replace(backup, target, null);
                        else
                            File.Move(backup, target);
                    }
                }
                catch (Exception)
                {
                    return 1; // Leave the recoverable backup if the replacement path is in use.
                }
                if (action == "restart" && originalHash is not null && File.Exists(target))
                {
                    using var verified = OpenExecutable(target);
                    if (Same(originalHash, Hash(verified)))
                    {
                        using var old = Start(target, restartArgs);
                    }
                }
                return 1;
            }
            finally
            {
                if (prepared)
                    TryDelete(incoming);
            }
        }
        catch (Exception)
        {
            return 1;
        }
    }

    internal static void CleanOldHelpers()
    {
        try
        {
            var directory = StagingDirectory;
            if ((File.GetAttributes(directory) & FileAttributes.ReparsePoint) != 0)
                return;
            var cutoff = DateTime.UtcNow.AddMinutes(-2);
            foreach (var path in Directory.EnumerateFiles(directory, "apply-*.exe"))
            {
                var name = Path.GetFileNameWithoutExtension(path);
                if (Guid.TryParseExact(name.AsSpan(6), "N", out _) && File.GetLastWriteTimeUtc(path) < cutoff)
                    TryDelete(path);
            }
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException)
        {
        }
    }

    private static void VerifyCandidate(FileStream candidate, FileStream current, Version version, Version running, string sha256)
    {
        if (version.Revision >= 0 || version.Build < 0 || version <= running || sha256.Length != 64 ||
            !Same(Convert.FromHexString(sha256), Hash(candidate)))
            throw new InvalidDataException("Setup could not validate the update checksum or version.");

        bool oldSigned = CheckExecutable(current, running);
        bool newSigned = CheckExecutable(candidate, version);
        if (oldSigned && !newSigned)
            throw new InvalidDataException("Signed Setup requires an Authenticode-signed update.");
        if (newSigned)
        {
            var publisher = SetupSignature.Signer(candidate.Name);
            if (oldSigned && !Same(SetupSignature.Signer(current.Name), publisher))
                throw new InvalidDataException("The update does not use the current Setup signing certificate.");
        }
    }

    private static bool CheckExecutable(FileStream stream, Version expected)
    {
        stream.Position = 0;
        using var reader = new PEReader(stream, PEStreamOptions.LeaveOpen);
        var header = reader.PEHeaders;
        var architecture = RuntimeInformation.ProcessArchitecture switch
        {
            Architecture.X64 => Machine.Amd64,
            Architecture.X86 => Machine.I386,
            Architecture.Arm64 => Machine.Arm64,
            _ => throw new PlatformNotSupportedException("Unknown Setup architecture."),
        };
        var version = FileVersionInfo.GetVersionInfo(stream.Name);
        if (header.CoffHeader.Machine != architecture || header.PEHeader?.Subsystem != Subsystem.WindowsGui ||
            header.IsDll || header.CorHeader is not null || version.ProductName != AppName ||
            version.OriginalFilename != AppName + ".dll" || version.FileMajorPart != expected.Major ||
            version.FileMinorPart != expected.Minor || version.FileBuildPart != expected.Build || version.FilePrivatePart != 0)
            throw new InvalidDataException("The update is not the expected native Forever XP Setup executable.");
        return header.PEHeader.CertificateTableDirectory.Size != 0;
    }

    private static FileStream OpenExecutable(string path, FileShare share = FileShare.Read)
    {
        if ((File.GetAttributes(path) & (FileAttributes.Directory | FileAttributes.ReparsePoint)) != 0)
            throw new IOException("Setup update files must be regular files.");
        var stream = new FileStream(path, FileMode.Open, FileAccess.Read, share);
        if (stream.Length > 0 && stream.Length <= MaxExecutableBytes)
            return stream;
        stream.Dispose();
        throw new IOException("Setup update file has an invalid size.");
    }

    private static string LocalStage(string path)
    {
        string full = Path.GetFullPath(path);
        string staging = StagingDirectory;
        if (!Path.GetDirectoryName(full)!.Equals(staging, StringComparison.OrdinalIgnoreCase) ||
            !Path.GetExtension(full).Equals(".exe", StringComparison.OrdinalIgnoreCase) ||
            (File.GetAttributes(staging) & FileAttributes.ReparsePoint) != 0)
            throw new IOException("Setup update files must be in the user's Updates folder.");
        return full;
    }

    private static bool Same(byte[] first, byte[] second) => CryptographicOperations.FixedTimeEquals(first, second);

    private static byte[] Hash(FileStream stream)
    {
        stream.Position = 0;
        return SHA256.HashData(stream);
    }

    private static void CopyExecutable(FileStream source, string destination)
    {
        source.Position = 0;
        var output = new FileStream(destination, FileMode.CreateNew, FileAccess.Write, FileShare.None);
        try
        {
            using (output)
            {
                source.CopyTo(output);
                output.Flush(flushToDisk: true);
            }
        }
        catch
        {
            TryDelete(destination);
            throw;
        }
    }

    private static Process Start(string path, string[] args)
    {
        var start = new ProcessStartInfo(path) { UseShellExecute = false, WorkingDirectory = Path.GetDirectoryName(path)! };
        foreach (string arg in args)
            start.ArgumentList.Add(arg);
        return Process.Start(start) ?? throw new IOException("Could not start Setup.");
    }

    private static void TryDelete(string path)
    {
        try { File.Delete(path); }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException) { }
    }

    private static bool FailedRecently(string target, string hash)
    {
        try
        {
            var failure = new FileInfo(FailurePath(target));
            return failure.Exists && failure.Length == 64 && failure.LastWriteTimeUtc >= DateTime.UtcNow.AddMinutes(-2) &&
                File.ReadAllText(failure.FullName).Equals(hash, StringComparison.OrdinalIgnoreCase);
        }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException)
        {
            return false;
        }
    }

    private static void RecordFailure(string target, string hash)
    {
        try { WowFiles.WriteAtomically(FailurePath(target), Encoding.ASCII.GetBytes(hash)); }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException) { }
    }

    private static string FailurePath(string target) => Path.Combine(StagingDirectory, $"failed-{PathKey(target)}.txt");

    private static string PathKey(string path) => Convert.ToHexString(SHA256.HashData(Encoding.UTF8.GetBytes(path.ToUpperInvariant())));
    private static string LockName(string path) => $"Local\\ForeverXP.Setup.Run.{PathKey(path)}";
    private static string TicketName(string ticket, string step) => $"Local\\ForeverXP.Setup.{step}.{ticket}";

    internal sealed class SetupLock(Mutex mutex) : IDisposable
    {
        internal static SetupLock? Acquire(string name, int milliseconds)
        {
            var mutex = new Mutex(false, name);
            try
            {
                if (mutex.WaitOne(milliseconds))
                    return new(mutex);
            }
            catch (AbandonedMutexException)
            {
                return new(mutex);
            }
            catch
            {
                mutex.Dispose();
                throw;
            }
            mutex.Dispose();
            return null;
        }

        public void Dispose()
        {
            mutex.ReleaseMutex();
            mutex.Dispose();
        }
    }
}

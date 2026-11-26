using System.Diagnostics;
using System.Runtime.InteropServices;

namespace ForeverXp.Setup;

internal sealed partial class SetupUsage
{
    private static readonly long Interval = 5 * Stopwatch.Frequency;
    private readonly double[] cpu = new double[12], ram = new double[12];
    private readonly nint process = GetCurrentProcess();
    private readonly uint processors = Math.Max(1u, GetActiveProcessorCount(ushort.MaxValue));
    private long lastAttempt, lastSample;
    private ulong lastCpu;
    private int count, next;

    internal bool Sample()
    {
        long now = Stopwatch.GetTimestamp();
        if (lastAttempt != 0 && now - lastAttempt < Interval)
            return false;
        lastAttempt = now;
        if (lastSample != 0 && now - lastSample > 2 * Interval)
        {
            count = next = 0;
            lastSample = 0;
        }

        var memory = new MemoryCounters { Size = (uint)Marshal.SizeOf<MemoryCounters>() };
        if (GetProcessTimes(process, out _, out _, out var kernel, out var user) == 0 ||
            GetProcessMemoryInfo(process, ref memory, memory.Size) == 0)
            return true;

        ulong cpuTime = kernel.Ticks + user.Ticks;
        if (lastSample != 0)
        {
            cpu[next] = Math.Clamp(100.0 * (cpuTime - lastCpu) /
                (Stopwatch.GetElapsedTime(lastSample, now).Ticks * (double)processors), 0, 100);
            ram[next] = memory.WorkingSetSize / (1024.0 * 1024);
            next = (next + 1) % cpu.Length;
            count = Math.Min(count + 1, cpu.Length);
        }
        lastSample = now;
        lastCpu = cpuTime;
        return true;
    }

    internal (string Ram, string Cpu) Describe()
    {
        if (count == 0)
            return ("RAM: measuring…", "CPU: measuring…");
        double cpuMedian = Median(cpu.AsSpan(0, count));
        string cpuDisplay = cpuMedian is > 0 and < 0.1 ? "<0.1%" : $"{cpuMedian:0.0}%";
        return ($"RAM: {Median(ram.AsSpan(0, count)):0.0} MiB", $"CPU: {cpuDisplay}");
    }

    private static double Median(ReadOnlySpan<double> samples)
    {
        Span<double> sorted = stackalloc double[samples.Length];
        samples.CopyTo(sorted);
        sorted.Sort();
        return (sorted[(sorted.Length - 1) / 2] + sorted[sorted.Length / 2]) / 2;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct FileTime
    {
        internal uint Low, High;
        internal readonly ulong Ticks => ((ulong)High << 32) | Low;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct MemoryCounters
    {
        internal uint Size, PageFaultCount;
        internal nuint PeakWorkingSetSize, WorkingSetSize, QuotaPeakPagedPoolUsage, QuotaPagedPoolUsage,
            QuotaPeakNonPagedPoolUsage, QuotaNonPagedPoolUsage, PagefileUsage, PeakPagefileUsage;
    }

    [LibraryImport("kernel32.dll")]
    private static partial nint GetCurrentProcess();

    [LibraryImport("kernel32.dll")]
    private static partial uint GetActiveProcessorCount(ushort groupNumber);

    [LibraryImport("kernel32.dll")]
    private static partial int GetProcessTimes(nint process, out FileTime creation, out FileTime exit,
        out FileTime kernel, out FileTime user);

    [LibraryImport("kernel32.dll", EntryPoint = "K32GetProcessMemoryInfo")]
    private static partial int GetProcessMemoryInfo(nint process, ref MemoryCounters counters, uint size);
}

using System.Reflection;

namespace ForeverXp.Setup;

internal static class Program
{
    internal static string Version { get; } = typeof(Program).Assembly.GetName().Version!.ToString(3);
    internal const string Title = "Forever XP Setup";

    [STAThread]
    private static int Main(string[] args)
    {
        if (args is ["--apply-update", ..])
            return SetupUpgrade.RunHelper(args);

        var com = Native.CoInitializeEx(0, 6);
        try
        {
            var (server, fixture, startup) = args switch
            {
                [] => (ConfiguredServer(), false, false),
                ["--startup"] => (ConfiguredServer(), false, true),
                ["--server", var origin] => (origin, true, false),
                ["--startup", "--server", var origin] => (origin, true, true),
                _ => throw new ArgumentException("Use --server followed by the Forever XP server origin."),
            };
            using var instance = fixture ? null : SetupUpgrade.EnterInstance();
            if (!fixture && instance is null)
            {
                SetupUpgrade.ShowExistingInstance();
                return 0;
            }
            if (!fixture)
                SetupUpgrade.CleanOldHelpers();

            var repository = typeof(Program).Assembly.GetCustomAttributes<AssemblyMetadataAttribute>()
                .FirstOrDefault(attribute => attribute.Key == "ForeverXp.UpdateRepository")?.Value;
            using var feed = fixture || string.IsNullOrWhiteSpace(repository) ? null : new SetupUpdateFeed(repository);
            using var client = new SyncClient(server);
            new SetupDialog(client, new SetupSettings(fixture, startup), startup, feed).Run();
            return 0;
        }
        catch (Exception exception)
        {
            Native.MessageBox(0, exception.Message, Title, 0x10);
            return 1;
        }
        finally
        {
            if (com >= 0)
                Native.CoUninitialize();
        }
    }

    private static string ConfiguredServer()
    {
        var origin = Environment.GetEnvironmentVariable("FOREVER_XP_SERVER_ORIGIN");
        if (string.IsNullOrWhiteSpace(origin))
            throw new InvalidOperationException("Set FOREVER_XP_SERVER_ORIGIN to your board operator's HTTPS server.");
        return origin.Trim();
    }
}

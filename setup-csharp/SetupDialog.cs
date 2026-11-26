using System.Collections.Concurrent;
using System.ComponentModel;
using System.Runtime.CompilerServices;
using System.Runtime.InteropServices;
using static ForeverXp.Setup.DialogLayout;

namespace ForeverXp.Setup;

internal sealed partial class SetupDialog(SyncClient client, SetupSettings settings, bool startup, SetupUpdateFeed? updateFeed = null)
{
    private string LinkInstructions => settings.IsolatedQa
        ? "Test mode uses sample codes."
        : "Get a one-time code with Link Channel on your Discord board.";
    private string TestSuffix => settings.IsolatedQa ? " (Test)" : "";
    private string WindowTitle => $"{Program.Title} {Program.Version}{TestSuffix}";
    private const string OfflineNotice = "Forever XP server unavailable. Retrying…";
    private const string SyncRetryNotice = "Character sync interrupted. Retrying…";
    private const string IncompatibleNotice = "The server uses an incompatible version of the Forever XP API.";
    private static SetupDialog? active;
    private readonly CancellationTokenSource lifetime = new();
    private readonly Dictionary<int, Indicator> indicators = [];
    private readonly Dictionary<int, string> detailsValues = [];
    private readonly SetupUsage usage = new();
    private Page hoverPage;
    private readonly uint activationMessage = settings.IsFixture ? 0 : SetupUpgrade.ActivationMessage;
    private Dispatcher? dispatcher;
    private SetupTray? tray;
    private nint window, doctor, detailsWindow;
    private string? root;
    private string notice = "", doctorText = "", headingText = "err: checking";
    private Link? identity;
    private TrackerInfo? tracker;
    private Task? serverProbe;
    private ServerStatus? server;
    private Func<Task>? queuedAction;
    private (string Folder, string Installed, string Bundled)? failedAutoUpdate;
    private (SetupUpdateCandidate Candidate, string Path)? stagedUpdate;
    private CancellationTokenSource? releaseCheck;
    private string? downloadingUpdate;
    private long nextReleaseCheck, nextTrackerRetry, nextDiscovery, nextChannelCheck, hoverStarted;
    private bool busy, refreshing, closing, installing, pairing, closeRequested, quitRequested, unavailable, channelsLoaded;
    private bool refreshRequested, updateApplyFailed;
    private bool UserActionInProgress => (busy && !refreshing) || queuedAction is not null;
    private bool CanLinkChannel => server is { Connection: ServerConnection.Connected, ChannelLinking: true } ||
        (identity is null && server is { Connection: ServerConnection.LinkRequired });

    private enum Indicator { Neutral, Ready, Attention, Error }

    internal unsafe void Run()
    {
        var previous = SynchronizationContext.Current;
        active = this;
        try
        {
            fixed (byte* template = Create(mainTitle: WindowTitle))
            {
                if (Native.DialogBox(Native.Module(0), template, 0, &Callback, 0) == -1)
                    throw new Win32Exception(Marshal.GetLastPInvokeError(), "Could not open Forever XP Setup.");
            }
        }
        finally
        {
            Stop();
            lifetime.Dispose();
            SynchronizationContext.SetSynchronizationContext(previous);
            active = null;
        }
    }

    [UnmanagedCallersOnly(CallConvs = [typeof(CallConvStdcall)])]
    private static nint Callback(nint hwnd, uint message, nuint wParam, nint lParam)
    {
        try
        {
            return active?.Handle(hwnd, message, wParam, lParam) ?? 0;
        }
        catch (Exception exception)
        {
            Native.MessageBox(hwnd, exception.Message, Program.Title, 0x10);
            Native.EndDialog(hwnd, 0);
            return 1;
        }
    }

    private nint Handle(nint hwnd, uint message, nuint parameter, nint details)
    {
        if (message == Native.InitDialog)
        {
            switch ((Page)details)
            {
                case Page.Doctor:
                    doctor = hwnd;
                    ReadTraySetting();
                    UpdateDoctor();
                    CopyDoctor();
                    return 1;
                case Page.Details:
                    detailsWindow = hwnd;
                    foreach (var row in detailsValues)
                        Native.SetText(hwnd, row.Key, row.Value);
                    return 1;
                case Page.Usage:
                    detailsWindow = hwnd;
                    UpdateUsage();
                    return 1;
            }
        }
        if (hwnd == doctor)
            return HandleDoctor(message, parameter);
        if (hwnd == detailsWindow)
            return message == 0x002B && PaintIndicator(details) ? 1 : 0;
        if (hwnd != window && message != Native.InitDialog)
            return 0;
        if (activationMessage != 0 && message == activationMessage)
        {
            ShowSetup();
            return 1;
        }
        if (tray?.HandleMessage(message, parameter, details) == true)
            return 1;
        switch (message)
        {
            case Native.InitDialog:
                window = hwnd;
                Initialize();
                return 1;
            case Native.Command:
                return HandleCommand((int)(parameter & 0xffff), (int)((parameter >> 16) & 0xffff)) ? 1 : 0;
            case 0x004E: // WM_NOTIFY
                return SetupSwitches.Handle(hwnd, details) ? 1 : 0;
            case 0x002B: // WM_DRAWITEM
                return PaintIndicator(details) ? 1 : 0;
            case 0x0115: // WM_VSCROLL
                return HandleSharingScroll(parameter, details) ? 1 : 0;
            case 0x0138 when details == Native.GetDlgItem(hwnd, Heading): // WM_CTLCOLORSTATIC
                _ = SetBkColor((nint)parameter, GetSysColor(15)); // COLOR_BTNFACE
                _ = SetTextColor((nint)parameter, GetSysColor(18)); // COLOR_BTNTEXT
                return GetSysColorBrush(15);
            case 0x02E0: // WM_DPICHANGED
            case 0x031A: // WM_THEMECHANGED
                dispatcher?.Post(_ => LayoutSharing(force: true), null);
                return 0;
            case 0x0005 when parameter == 0: // WM_SIZE / SIZE_RESTORED
                LayoutSharing();
                return 0;
            case Native.Timer when parameter == 1:
                if (!DestinationIsDropped())
                    Begin(RefreshAsync, refresh: true);
                return 1;
            case Native.Timer when parameter == 2:
                UpdateHover();
                return 1;
            case Native.AppCallback:
                dispatcher?.Drain();
                return 1;
            case Native.Close:
                CloseDialog();
                return 1;
            case Native.EndSession when parameter != 0:
                Stop();
                Native.EndDialog(hwnd, 0);
                return 1;
            case Native.Destroy:
                Stop();
                return 0;
            default:
                return 0;
        }
    }

    private void Initialize()
    {
        dispatcher = new(window);
        SynchronizationContext.SetSynchronizationContext(dispatcher);
        tray = new(window, Program.Title + TestSuffix, ShowSetup, QuitFromTray);
        tray.SetIconVisible(settings.ShowTrayIcon);
        ReadSettings();
        ShowClientStatus();
        ShowServerStatus();
        InitializeSharing();
        Native.Send(window, Heading, 0x00D3, 3, 0); // EM_SETMARGINS: align the text with Run Doctor.

        try
        {
            identity = client.ReadLink();
        }
        catch (Exception)
        {
            SetNotice("Use a fresh Discord code to restore channel linking.");
        }
        ShowAccount();
        usage.Sample();
        Native.SetTimer(window, 2, 180, 0);
        Begin(RefreshAsync, refresh: true);
        if (startup && settings.RunInBackground)
            dispatcher.Post(_ => HideInBackground(), null);
    }

    private bool HandleCommand(int id, int notification)
    {
        switch (id)
        {
            case Cancel:
                CloseDialog();
                return true;
            case Doctor when notification == 0:
                OpenDoctor();
                return true;
            case RunAtStartup when notification == 0:
                ChangeSetting(id, settings.SetRunAtStartup, "Could not save Start with Windows.");
                return true;
            case RunInBackground when notification == 0:
                if (ChangeSetting(id, settings.SetRunInBackground, "Could not save Run in background.", clearNotice: false))
                    LayoutSharing();
                return true;
            case AutoUpdate when notification == 0:
                if (ChangeSetting(id, settings.SetAutoUpdate, "Could not save Auto-update."))
                    ChangeAutoUpdate();
                return true;
            default:
                return HandleSharingCommand(id, notification);
        }
    }

    private bool ChangeSetting(int control, Action<bool> save, string error, bool clearNotice = true, nint owner = 0)
    {
        const uint getCheck = 0x00F0;
        try
        {
            save(Native.Send(owner == 0 ? window : owner, control, getCheck, 0, 0) == 1);
            if (clearNotice)
                SetNotice("");
            return true;
        }
        catch (Exception failure)
        {
            ReadSettings();
            if (owner == 0)
                SetNotice(failure is IOException ? failure.Message : error);
            else
            {
                ReadTraySetting();
                Native.SetText(owner, DoctorNotice, error);
            }
            return false;
        }
    }

    private void ReadSettings()
    {
        const uint setCheck = 0x00F1;
        Native.Send(window, RunAtStartup, setCheck, settings.RunAtStartup ? 1u : 0u, 0);
        Native.Send(window, RunInBackground, setCheck, settings.RunInBackground ? 1u : 0u, 0);
        Native.Send(window, AutoUpdate, setCheck, settings.AutoUpdate ? 1u : 0u, 0);
    }

    private void ReadTraySetting() => Native.Send(doctor, ShowTrayIcon, 0x00F1, settings.ShowTrayIcon ? 1u : 0u, 0);

    private void RequestRefresh()
    {
        if (busy)
            refreshRequested = true;
        else
            Begin(RefreshAsync, refresh: true);
    }

    private void ChangeAutoUpdate()
    {
        nextReleaseCheck = 0;
        if (settings.AutoUpdate)
        {
            failedAutoUpdate = null;
            nextTrackerRetry = 0;
            ShowClientStatus();
            CheckClientUpdate();
            RequestRefresh();
            return;
        }
        releaseCheck?.Cancel();
        DiscardStagedUpdate();
        ShowClientStatus();
    }

    private async void CheckClientUpdate()
    {
        if (updateFeed is null || settings.IsFixture || !settings.AutoUpdate || closing ||
            releaseCheck is not null || stagedUpdate is not null || Environment.TickCount64 < nextReleaseCheck)
            return;

        using var check = CancellationTokenSource.CreateLinkedTokenSource(lifetime.Token);
        releaseCheck = check;
        nextReleaseCheck = Environment.TickCount64 + (long)TimeSpan.FromMinutes(30).TotalMilliseconds;
        try
        {
            var candidate = await updateFeed.CheckAsync(check.Token);
            check.Token.ThrowIfCancellationRequested();
            if (candidate is null)
            {
                ShowClientStatus();
                return;
            }

            var directory = SetupUpgrade.StagingDirectory;
            Directory.CreateDirectory(directory);
            var destination = Path.Combine(directory, $"{Guid.NewGuid():N}.exe");
            downloadingUpdate = destination;
            ShowClientStatus("Downloading update…", Indicator.Neutral);
            await updateFeed.StageAsync(candidate, destination, check.Token);
            check.Token.ThrowIfCancellationRequested();
            downloadingUpdate = null;
            stagedUpdate = (candidate, destination);
            ShowClientStatus($"{candidate.Version} ready to install", Indicator.Attention);
            ApplyClientUpdateInTray();
        }
        catch (OperationCanceledException) when (check.IsCancellationRequested)
        {
        }
        catch (Exception) when (!closing)
        {
            if (settings.AutoUpdate)
                ShowClientStatus("Could not check or download update", Indicator.Attention);
        }
        finally
        {
            if (downloadingUpdate is string path)
                DeleteUpdate(path);
            downloadingUpdate = null;
            releaseCheck = null;
        }
    }

    private void ShowClientStatus(string? message = null, Indicator state = Indicator.Ready)
    {
        if (message is null && settings.AutoUpdate && !settings.IsFixture && updateFeed is null)
        {
            message = "Release source unavailable";
            state = Indicator.Neutral;
        }
        SetDetail(ClientVersion, message is null ? Program.Version : $"{Program.Version} · {message}");
        Mark(ClientState, state);
        UpdateDoctor();
    }

    private bool ApplyClientUpdateInTray() => !busy && tray?.IsHidden == true && !updateApplyFailed && ApplyClientUpdate();

    private bool ApplyClientUpdate()
    {
        if (closing || !settings.AutoUpdate || stagedUpdate is not { } update)
            return false;
        try
        {
            SetupUpgrade.Schedule(update.Path, update.Candidate.Version, update.Candidate.Sha256,
                startHidden: tray?.IsHidden == true);
        }
        catch (Exception)
        {
            updateApplyFailed = true;
            ShowClientStatus("Could not apply update", Indicator.Attention);
            return false;
        }

        stagedUpdate = null; // The replacement process now owns the file.
        CloseDialog(forceQuit: true);
        return true;
    }

    private void DiscardStagedUpdate()
    {
        if (stagedUpdate is { } update)
            DeleteUpdate(update.Path);
        stagedUpdate = null;
        updateApplyFailed = false;
    }

    private static void DeleteUpdate(string path)
    {
        try { File.Delete(path); }
        catch (Exception error) when (error is IOException or UnauthorizedAccessException) { }
    }

    private async void Begin(Func<Task> operation, bool refresh = false)
    {
        if (closing)
            return;
        if (busy)
        {
            if (!refresh && refreshing && queuedAction is null)
            {
                queuedAction = operation;
                UpdateControls();
            }
            return;
        }
        busy = true;
        refreshing = refresh;
        Native.KillTimer(window, 1);
        UpdateControls();
        try
        {
            await operation();
        }
        catch (OperationCanceledException) when (closing)
        {
        }
        catch (Exception exception)
        {
            if (!closing)
                Explain(exception.Message);
        }
        finally
        {
            busy = refreshing = false;
            var action = queuedAction;
            queuedAction = null;
            if (!closing && action is not null)
                Begin(action);
            else if (!closing && !ApplyClientUpdateInTray())
            {
                UpdateControls();
                Native.SetTimer(window, 1, 5000, 0);
                if (refreshRequested)
                {
                    refreshRequested = false;
                    Begin(RefreshAsync, refresh: true);
                }
            }
        }
    }

    private Task BrowseAsync()
    {
        var folder = Native.PickFolder(doctor == 0 ? window : doctor);
        if (folder is null)
            return Task.CompletedTask;
        var found = WowFiles.ResolveRoot(folder);
        if (found is null || !settings.AllowsFolder(found))
        {
            Explain(settings.IsolatedQa ? "Choose a WoW Forever folder inside this QA profile." :
                "Choose a folder containing WoW Forever.");
            return Task.CompletedTask;
        }
        root = found;
        nextTrackerRetry = 0;
        failedAutoUpdate = null;
        ResetLists();
        refreshRequested = true;
        Explain("");
        try
        {
            WowFiles.RememberRoot(found);
        }
        catch (Exception)
        {
            Explain("WoW folder selected for this session.");
        }
        return Task.CompletedTask;
    }

    private async Task InstallAsync()
    {
        if (ManualTrackerAction && root is string folder)
        {
            await InstallTrackerAsync(folder, TrackerWork.Manual);
            refreshRequested = true;
        }
    }

    private enum TrackerWork { Manual, Missing, Outdated }

    private async Task InstallTrackerAsync(string folder, TrackerWork work)
    {
        installing = true;
        try
        {
            var result = await Task.Run(() => work switch
            {
                TrackerWork.Missing => WowFiles.InstallIfMissing(folder),
                TrackerWork.Outdated => WowFiles.UpdateIfOutdated(folder),
                _ => WowFiles.Install(folder),
            }, lifetime.Token);
            if (result is null)
                return;
            Explain(result.Contains("to load the update", StringComparison.Ordinal)
                ? $"{result} Use /reload again to save your character."
                : result.Contains("/reload", StringComparison.Ordinal) ? result
                : work == TrackerWork.Manual ? $"{result} Log in to WoW and type /reload to save your character." : "");
        }
        finally
        {
            installing = false;
            FinishCloseIfRequested();
        }
    }

    private async Task RefreshAsync()
    {
        CheckClientUpdate();
        var probe = ProbeServer();
        if (root is not null && WowFiles.ResolveRoot(root) is null)
        {
            root = null;
            nextDiscovery = 0;
            ResetLists();
        }
        if (root is null && Environment.TickCount64 >= nextDiscovery)
        {
            nextDiscovery = Environment.TickCount64 + 30_000;
            var found = await Task.Run(() => WowFiles.FindRoot(autoDiscover: !settings.IsolatedQa), lifetime.Token);
            root = found is not null && settings.AllowsFolder(found) ? found : null;
        }
        var folder = root;
        tracker = WowFiles.Status(folder);
        ShowWowStatus(tracker, folder);

        bool missing = tracker.Action == "&Install tracker";
        bool outdated = settings.AutoUpdate && tracker.Action == "&Update tracker";
        if (folder is not null && (missing || outdated))
        {
            var update = (folder, tracker.InstalledVersion ?? "", tracker.BundledVersion);
            if (update != failedAutoUpdate && Environment.TickCount64 >= nextTrackerRetry)
            {
                try
                {
                    await InstallTrackerAsync(folder, missing ? TrackerWork.Missing : TrackerWork.Outdated);
                    if (closing)
                        return;
                    tracker = WowFiles.Status(folder);
                    ShowWowStatus(tracker, folder);
                }
                catch (TrackerUpdateDeferredException error) when (!closing)
                {
                    nextTrackerRetry = Environment.TickCount64 + 30_000;
                    Explain(error.Message);
                }
                catch (Exception) when (!closing)
                {
                    failedAutoUpdate = update;
                    Explain("Setup couldn’t prepare the tracker. Open Doctor for help.");
                }
            }
        }
        if (closing)
            return;
        if (identity is null)
            return;
        await probe;
        if (identity is not { } link)
            return;
        if (!CanLinkChannel)
        {
            ShowSyncUnavailable();
            return;
        }
        try
        {
            var refreshed = linkedBoards;
            if (!channelsLoaded || unavailable || Environment.TickCount64 >= nextChannelCheck)
            {
                refreshed = await client.LinkedChannelsAsync(link, lifetime.Token);
                nextChannelCheck = Environment.TickCount64 + 60_000;
            }
            bool haveDestination = refreshed.Any(board => board.Available);
            IReadOnlyList<SavedCharacter> saved = folder is null || !haveDestination
                ? [] : await Task.Run(() => WowFiles.ReadCharacters(folder), lifetime.Token);
            var synced = haveDestination ? await client.SyncAsync(link, saved, lifetime.Token) : new SyncResult([], "");
            ReconcileReplacement(refreshed, synced.Characters);
            ApplyLists(refreshed, synced.Characters);
            unavailable = false;
            ShowServerStatus();
        }
        catch (LinkRejectedException)
        {
            ResetLink();
        }
        catch (Exception) when (!closing)
        {
            ShowSyncUnavailable();
        }
    }

    private void ShowWowStatus(TrackerInfo info, string? folder)
    {
        SetDetail(FolderPath, folder ?? "WoW Forever folder needed");
        Mark(FolderState, folder is null ? Indicator.Attention : Indicator.Ready);

        var installed = info.InstalledVersion;
        var bundled = $"Bundled {info.BundledVersion}";
        var (message, state) = info.Action switch
        {
            "&Install tracker" => ($"Not installed · {bundled}", Indicator.Attention),
            "&Update tracker" => ($"Installed {installed} · Update to {info.BundledVersion}", Indicator.Attention),
            "&Repair tracker" => ($"Repair needed · {installed} installed · {bundled}", Indicator.Attention),
            _ when folder is null => ($"Folder needed · {bundled}", Indicator.Neutral),
            _ when info.Message == "Tracker installed" =>
                (installed == info.BundledVersion ? $"Installed {installed}" : $"Installed {installed} · {bundled}", Indicator.Ready),
            _ when info.Message == "Installed tracker is unrecognized" => ($"Unrecognized files · {bundled}", Indicator.Error),
            _ => ($"{info.Message} · {bundled}", Indicator.Error),
        };
        SetDetail(Tracker, message);
        Mark(TrackerState, state);
    }

    private Task ProbeServer()
    {
        if (serverProbe is not { IsCompleted: false })
            serverProbe = ReadServerAsync();
        return serverProbe;
    }

    private async Task ReadServerAsync()
    {
        var checkedIdentity = identity;
        try
        {
            var result = await client.PollServerAsync(checkedIdentity, lifetime.Token);
            if (identity != checkedIdentity)
                return;
            server = result;
            if (result.Connection == ServerConnection.LinkRequired && checkedIdentity is not null)
                ResetLink();
        }
        catch (OperationCanceledException) when (closing)
        {
        }
        catch (Exception)
        {
            server = new(ServerConnection.Unavailable, null);
        }
        finally
        {
            if (!closing)
            {
                ShowServerStatus();
                UpdateControls();
            }
        }
    }

    private void ShowServerStatus()
    {
        var version = server?.Version;
        var (message, state) = server?.Connection switch
        {
            ServerConnection.Connected when unavailable =>
                (version is null ? "Sync unavailable · Retrying" : $"Sync unavailable · {version}", Indicator.Error),
            ServerConnection.Connected when server is { ChannelLinking: false } =>
                ($"Server update needed · {version ?? "Version not reported"}", Indicator.Attention),
            ServerConnection.Connected => ($"Connected · {version ?? "Version not reported"}", Indicator.Ready),
            ServerConnection.LinkRequired => ("Link a channel to check the server", Indicator.Neutral),
            ServerConnection.Incompatible => ($"Incompatible API · {version ?? "Version not reported"}", Indicator.Error),
            ServerConnection.Unavailable => ("Unavailable · Retrying", Indicator.Error),
            _ => ("Checking connection…", Indicator.Neutral),
        };
        SetDetail(Server, message);
        Mark(ServerState, state);
    }

    private void ShowSyncUnavailable()
    {
        unavailable = true;
        ShowServerStatus();
    }

    private void ShowAccount()
    {
        var linked = identity is not null;
        string account = linked ? $"Linked as {identity!.Name}" : "";
        Set(LinkedAs, linked ? account : LinkInstructions);
        SetDetail(Account, !linked ? "Not linked" : linkedBoards.Count == 0 ? $"{account} · Link a channel" :
            SharingConfigured ? account : $"{account} · Choose a character to share");
        Mark(DiscordState, !linked ? Indicator.Neutral : SharingConfigured ? Indicator.Ready : Indicator.Attention);
    }

    private void ResetLists()
    {
        client.ResetSyncState();
        unavailable = false;
        channelsLoaded = false;
        nextChannelCheck = 0;
        ResetSharingLists();
        ShowServerStatus();
    }

    private void ResetLink()
    {
        client.ForgetLink();
        identity = null;
        ResetLists();
        ShowAccount();
        SetNotice("The Discord link expired. Get a new code from your board.");
    }

    private void UpdateControls()
    {
        string status = ReadinessText();
        if (status != headingText)
        {
            headingText = status;
            Set(Heading, status);
            _ = InvalidateRect(Native.GetDlgItem(window, Heading), 0, 1);
        }
        Mark(ReadinessState, status == "OK" ? Indicator.Ready : Indicator.Attention);
        ShowGuidance();
        UpdateDoctor();
        UpdateSharingControls();
    }

    private string ReadinessText() => (root, tracker, server) switch
    {
        (_, null, _) => "err: checking",
        (null, _, _) => "err: WoW not found",
        (_, { Action: "&Install tracker" }, _) => "err: tracker missing",
        (_, { Action: "&Update tracker" }, _) => "err: update tracker",
        (_, { Action: "&Repair tracker" }, _) => "err: repair tracker",
        (_, { Message: not "Tracker installed" }, _) => "err: tracker unverified",
        (_, _, null) => "err: checking server",
        (_, _, { Connection: ServerConnection.Incompatible }) => "err: incompatible server",
        (_, _, { Connection: ServerConnection.Unavailable }) => "err: server unavailable",
        (_, _, { Connection: ServerConnection.LinkRequired }) => "err: link a channel",
        (_, _, { ChannelLinking: false }) => "err: server update needed",
        _ when unavailable => "err: sync unavailable",
        _ when Linking => "err: link a channel",
        _ when !channelsLoaded => "err: checking channels",
        _ when channels.Count == 0 => "err: no available channel",
        _ when choices.Count == 0 => "err: no character save",
        _ when !SharingConfigured => "err: choose a character",
        _ => "OK",
    };

    private void SetNotice(string message)
    {
        notice = message;
        ShowGuidance();
    }

    private void ShowGuidance()
    {
        string guidance = notice.Length != 0 ? notice : (root, tracker, server) switch
        {
            (null, not null, _) => "Open Doctor to choose your WoW Forever folder.",
            (_, { Action: "&Repair tracker" }, _) => "Open Doctor to repair the tracker.",
            (_, { Message: "Installed tracker is unrecognized" }, _) => "Open Doctor for help identifying the installed tracker.",
            (_, _, { Connection: ServerConnection.Incompatible }) => IncompatibleNotice,
            (_, _, { Connection: ServerConnection.Unavailable }) => OfflineNotice,
            (_, _, { Connection: ServerConnection.LinkRequired }) => "",
            (_, _, { ChannelLinking: false }) => "The server needs an update to link Discord channels.",
            _ when unavailable => SyncRetryNotice,
            _ => "",
        };
        Set(Notice, guidance);
        bool show = guidance.Length != 0;
        Show(Notice, show);
        if (noticeVisible != show)
        {
            noticeVisible = show;
            LayoutSharing();
        }
    }

    private void Explain(string message)
    {
        SetNotice(message);
        if (doctor != 0)
            Native.SetText(doctor, DoctorNotice, message);
    }

    private unsafe void OpenDoctor()
    {
        HideDetails();
        nint result;
        fixed (byte* template = Create(Page.Doctor))
            result = Native.DialogBox(Native.Module(0), template, window, &Callback, (nint)Page.Doctor);
        doctor = 0;
        doctorText = "";
        if (result == -1)
            SetNotice("Could not open Forever XP Doctor.");
        else if (result == Quit)
            CloseDialog(forceQuit: true);
        else if (result == ClientUpdate)
            Begin(() =>
            {
                ApplyClientUpdate();
                return Task.CompletedTask;
            });
    }

    private nint HandleDoctor(uint message, nuint parameter)
    {
        if (message == Native.EndSession && parameter != 0)
        {
            Native.EndDialog(doctor, Quit);
            return 1;
        }
        if (message == Native.Close)
        {
            Native.EndDialog(doctor, 0);
            return 1;
        }
        if (message != Native.Command || (parameter >> 16 & 0xffff) != 0)
            return 0;
        switch ((int)(parameter & 0xffff))
        {
            case Cancel:
                Native.EndDialog(doctor, 0);
                return 1;
            case Copy:
                CopyDoctor();
                return 1;
            case Browse:
                Begin(BrowseAsync);
                return 1;
            case Install when ManualTrackerAction:
                Begin(InstallAsync);
                return 1;
            case ShowTrayIcon:
                if (ChangeSetting(ShowTrayIcon, settings.SetShowTrayIcon, "Could not save Show tray icon.",
                    clearNotice: false, owner: doctor))
                {
                    tray?.SetIconVisible(settings.ShowTrayIcon);
                    UpdateDoctor();
                    Native.SetText(doctor, DoctorNotice, "Copy again to include the tray setting.");
                }
                return 1;
            case Quit:
                Native.EndDialog(doctor, Quit);
                return 1;
            case ClientUpdate when !UserActionInProgress && stagedUpdate is not null:
                Native.EndDialog(doctor, ClientUpdate);
                return 1;
            default:
                return 0;
        }
    }

    private bool ManualTrackerAction => tracker?.Action is "&Repair tracker" or "&Update tracker";

    private void UpdateDoctor()
    {
        if (doctor == 0)
            return;
        string report = DoctorReport.Create(root, tracker, server, identity is not null, linkedBoards.Count,
            SharingConfigured, unavailable, settings);
        if (report != doctorText)
        {
            doctorText = report;
            Native.SetText(doctor, Report, report);
        }
        var repair = Native.GetDlgItem(doctor, Install);
        var update = Native.GetDlgItem(doctor, ClientUpdate);
        Native.SetTextIfChanged(doctor, Install, tracker?.Action ?? "");
        Native.SetControlVisible(repair, ManualTrackerAction);
        Native.SetControlVisible(update, stagedUpdate is not null);
        bool enabled = !UserActionInProgress;
        Native.SetControlEnabled(Native.GetDlgItem(doctor, Browse), enabled);
        Native.SetControlEnabled(repair, enabled);
        Native.SetControlEnabled(update, enabled);
    }

    private void CopyDoctor()
    {
        UpdateDoctor();
        bool copied = SetupClipboard.TryCopy(doctor, doctorText, settings.IsFixture);
        Native.SetText(doctor, DoctorNotice, copied ? "Report copied." : "Could not open the clipboard. Select the report to copy it.");
    }

    private void SetDetail(int control, string value)
    {
        if (detailsValues.TryGetValue(control, out string? current) && current == value)
            return;
        detailsValues[control] = value;
        if (detailsWindow != 0)
            Native.SetText(detailsWindow, control, value);
    }

    private unsafe void UpdateHover()
    {
        bool sampled = usage.Sample();
        nint header = Native.GetDlgItem(window, Heading);
        if (doctor != 0 || tray?.IsHidden == true || GetForegroundWindow() != window ||
            Native.GetCursorPos(out var point) == 0 ||
            GetWindowRect(Native.GetDlgItem(window, ReadinessState), out var dot) == 0 ||
            GetWindowRect(header, out var heading) == 0 ||
            GetWindowRect(Native.GetDlgItem(window, RunInBackground), out var background) == 0)
        {
            HideDetails();
            return;
        }

        var page = background.Contains(point) ? Page.Usage :
            dot.Contains(point) || (heading.Contains(point) && GetFocus() != header) ? Page.Details : Page.Main;
        if (page == Page.Main)
        {
            if (hoverPage == Page.Usage || detailsWindow == 0 ||
                GetWindowRect(detailsWindow, out var preview) == 0 || !preview.Contains(point))
                HideDetails();
        }
        else if (page != hoverPage)
        {
            HideDetails();
            hoverPage = page;
            hoverStarted = Environment.TickCount64;
        }

        if (detailsWindow != 0)
        {
            if (hoverPage == Page.Usage && sampled)
                UpdateUsage();
            return;
        }
        if (page == Page.Main || Environment.TickCount64 - hoverStarted < 350)
            return;

        fixed (byte* template = Create(page))
        {
            var popup = CreateDialog(Native.Module(0), template, window, &Callback, (nint)page);
            if (popup != 0)
            {
                int left, top;
                if (page == Page.Usage)
                {
                    GetWindowRect(popup, out var bounds);
                    left = background.Right - (bounds.Right - bounds.Left);
                    top = GetWindowRect(Native.GetDlgItem(window, AutoUpdate), out var lastSwitch) != 0
                        ? lastSwitch.Bottom : background.Bottom;
                }
                else
                {
                    left = dot.Left;
                    top = GetWindowRect(Native.GetDlgItem(window, StatusGroup), out var group) != 0 ? group.Bottom : dot.Bottom;
                }
                _ = SetWindowPos(popup, 0, left, top, 0, 0, 0x0051); // Show without activating.
            }
        }
    }

    private void UpdateUsage()
    {
        var (ram, cpu) = usage.Describe();
        Native.SetTextIfChanged(detailsWindow, UsageRam, ram);
        Native.SetTextIfChanged(detailsWindow, UsageCpu, cpu);
    }

    private void HideDetails()
    {
        hoverPage = Page.Main;
        hoverStarted = 0;
        if (detailsWindow != 0)
        {
            _ = DestroyWindow(detailsWindow);
            detailsWindow = 0;
        }
    }

    private void HideInBackground()
    {
        HideDetails();
        tray?.Hide();
        ApplyClientUpdateInTray();
    }

    private void ShowSetup()
    {
        tray?.Show();
        if (doctor != 0)
            Native.SetForegroundWindow(doctor);
    }

    private void QuitFromTray()
    {
        if (doctor != 0)
            Native.EndDialog(doctor, Quit);
        else
            CloseDialog(forceQuit: true);
    }

    private void CloseDialog(bool forceQuit = false)
    {
        bool quit = forceQuit || !settings.RunInBackground;
        if (installing || pairing)
        {
            closeRequested = true;
            quitRequested |= quit;
            Explain(installing ? "Finishing tracker installation…" : "Waiting for Discord linking to finish…");
            return;
        }
        if (!quit)
        {
            HideInBackground();
            return;
        }
        Stop();
        Native.EndDialog(window, 0);
    }

    private void FinishCloseIfRequested()
    {
        if (!closeRequested)
            return;
        closeRequested = false;
        bool forceQuit = quitRequested;
        quitRequested = false;
        CloseDialog(forceQuit);
    }

    private void Stop()
    {
        if (closing)
            return;
        closing = true;
        HideDetails();
        lifetime.Cancel();
        if (downloadingUpdate is string download)
            DeleteUpdate(download);
        DiscardStagedUpdate();
        tray?.Dispose();
        dispatcher?.Stop();
    }

    private void Mark(int control, Indicator state)
    {
        if (indicators.TryGetValue(control, out var current) && current == state)
            return;
        indicators[control] = state;
        nint owner = control == ReadinessState ? window : detailsWindow;
        if (owner != 0)
            _ = InvalidateRect(Native.GetDlgItem(owner, control), 0, 1);
    }

    private unsafe bool PaintIndicator(nint details)
    {
        var item = (DrawItem*)details;
        if (item == null || item->Type != 5 || !indicators.TryGetValue((int)item->Id, out var state))
            return false;

        const int dialogBackground = 15; // COLOR_BTNFACE
        const int dcBrush = 18, nullPen = 8;
        uint background = GetSysColor(dialogBackground);
        bool darkBackground = (background & 255) + ((background >> 8) & 255) + (background >> 16) < 384;
        uint color = state switch
        {
            Indicator.Ready => darkBackground ? 0x0084E49Bu : 0x00407618u,
            Indicator.Attention => darkBackground ? 0x0064D5FFu : 0x0000619Bu,
            Indicator.Error => darkBackground ? 0x008F9AFFu : 0x003333B7u,
            _ => darkBackground ? 0x00BCBCBCu : 0x00676767u,
        };
        uint dpi = Math.Max(96u, Native.GetDpiForWindow(item->Window));
        int units = item->Id == ReadinessState ? 8 : 9;
        int diameter = (int)((units * dpi + 48) / 96);
        var bounds = item->Bounds;
        int left = bounds.Left + (bounds.Right - bounds.Left - diameter) / 2;
        int top = bounds.Top + (bounds.Bottom - bounds.Top - diameter) / 2;
        if (item->Id == ReadinessState)
            top += (int)((dpi + 96) / 192); // Half a DIP aligns with the text's painted center.
        nint context = item->Context;
        _ = FillRect(context, in bounds, GetSysColorBrush(dialogBackground));
        nint oldBrush = SelectObject(context, GetStockObject(dcBrush));
        nint oldPen = SelectObject(context, GetStockObject(nullPen));
        uint oldColor = SetDCBrushColor(context, color);
        _ = Ellipse(context, left, top, left + diameter, top + diameter);
        _ = SetDCBrushColor(context, oldColor);
        _ = SelectObject(context, oldPen);
        _ = SelectObject(context, oldBrush);
        return true;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct DrawItem
    {
        internal uint Type, Id, ItemId, Action, State;
        internal nint Window, Context;
        internal DialogRectangle Bounds;
        internal nuint ItemData;
    }

    [LibraryImport("user32.dll")]
    private static partial int InvalidateRect(nint window, nint rectangle, int erase);

    [LibraryImport("user32.dll")]
    private static partial uint GetSysColor(int element);

    [LibraryImport("user32.dll")]
    private static partial nint GetSysColorBrush(int element);

    [LibraryImport("user32.dll")]
    private static partial int FillRect(nint context, in DialogRectangle rectangle, nint brush);

    [LibraryImport("gdi32.dll")]
    private static partial nint GetStockObject(int objectId);

    [LibraryImport("gdi32.dll")]
    private static partial nint SelectObject(nint context, nint graphic);

    [LibraryImport("gdi32.dll")]
    private static partial uint SetDCBrushColor(nint context, uint color);

    [LibraryImport("gdi32.dll")]
    private static partial uint SetBkColor(nint context, uint color);

    [LibraryImport("gdi32.dll")]
    private static partial uint SetTextColor(nint context, uint color);

    [LibraryImport("gdi32.dll")]
    private static partial int Ellipse(nint context, int left, int top, int right, int bottom);

    [StructLayout(LayoutKind.Sequential)]
    private struct DialogRectangle
    {
        internal int Left, Top, Right, Bottom;

        internal readonly bool Contains(Native.Point point) =>
            point.X >= Left && point.X < Right && point.Y >= Top && point.Y < Bottom;
    }

    [LibraryImport("user32.dll", EntryPoint = "CreateDialogIndirectParamW")]
    private static unsafe partial nint CreateDialog(nint instance, byte* template, nint owner,
        delegate* unmanaged[Stdcall]<nint, uint, nuint, nint, nint> callback, nint data);

    [LibraryImport("user32.dll")]
    private static partial int DestroyWindow(nint window);

    [LibraryImport("user32.dll")]
    private static partial nint GetForegroundWindow();

    [LibraryImport("user32.dll")]
    private static partial nint GetFocus();

    [LibraryImport("user32.dll")]
    private static partial int GetWindowRect(nint window, out DialogRectangle rectangle);

    [LibraryImport("user32.dll")]
    private static partial int SetWindowPos(nint window, nint insertAfter, int x, int y, int width, int height, uint flags);

    private void Show(int control, bool visible) => Native.SetControlVisible(Native.GetDlgItem(window, control), visible);
    private void Enable(int control, bool enabled) => Native.SetControlEnabled(Native.GetDlgItem(window, control), enabled);
    private void Set(int control, string value) => Native.SetTextIfChanged(window, control, value);
    private sealed class Dispatcher(nint window) : SynchronizationContext
    {
        private readonly ConcurrentQueue<(SendOrPostCallback Callback, object? State)> pending = new();
        private volatile bool stopped;

        public override void Post(SendOrPostCallback callback, object? state)
        {
            if (stopped)
                return;
            pending.Enqueue((callback, state));
            Native.Post(window, Native.AppCallback, 0, 0);
        }

        internal void Drain()
        {
            while (!stopped && pending.TryDequeue(out var work))
                work.Callback(work.State);
        }

        internal void Stop() => stopped = true;
    }
}

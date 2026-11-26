param([string]$WallpaperPath, [string]$WindowBounds)

$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms, System.Drawing, Microsoft.CSharp

Add-Type -ReferencedAssemblies System, System.Core, System.Windows.Forms, System.Drawing, Microsoft.CSharp -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.ComponentModel;
using System.Drawing;
using System.Runtime.InteropServices;
using System.Security.Principal;
using System.Threading;
using System.Windows.Forms;

namespace ForeverXp.Qa
{
    [ComImport, Guid("302D8188-0052-4807-806A-362B628F9AC5")]
    [InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
    internal interface IExtendedRdpSettings
    {
        [PreserveSig]
        int PutProperty([MarshalAs(UnmanagedType.BStr)] string name,
                        [In, MarshalAs(UnmanagedType.Struct)] ref object value);

        [PreserveSig]
        int GetProperty([MarshalAs(UnmanagedType.BStr)] string name,
                        [MarshalAs(UnmanagedType.Struct)] out object value);
    }

    public sealed class ChildDesktop : Form
    {
        private const int WmDpiChanged = 0x02E0;
        private event EventHandler MonitorDpiChanged;

        [StructLayout(LayoutKind.Sequential)]
        private struct NativeRect { public int Left, Top, Right, Bottom; }

        [DllImport("user32.dll")]
        private static extern IntPtr SetThreadDpiAwarenessContext(IntPtr context);

        [DllImport("user32.dll", SetLastError = true)]
        private static extern bool SetProcessDpiAwarenessContext(IntPtr context);

        [DllImport("user32.dll")]
        private static extern uint GetDpiForWindow(IntPtr window);

        [DllImport("user32.dll")]
        private static extern bool GetClientRect(IntPtr window, out NativeRect rectangle);

        [DllImport("user32.dll", SetLastError = true)]
        private static extern bool SetWindowPos(IntPtr window, IntPtr insertAfter, int x, int y,
            int width, int height, uint flags);

        [DllImport("wtsapi32.dll", SetLastError = true)]
        private static extern bool WTSIsChildSessionsEnabled(out bool enabled);

        [DllImport("wtsapi32.dll", SetLastError = true)]
        private static extern bool WTSGetChildSessionId(out uint sessionId);

        private struct DisplayMode
        {
            public readonly uint Width, Height, Dpi;
            public readonly bool ExceedsViewport;

            public DisplayMode(int width, int height, uint dpi)
            {
                // The RDP display channel caps each dimension and requires an even width.
                Width = (uint)Math.Max(200, Math.Min(8192, width)) & ~1u;
                Height = (uint)Math.Max(200, Math.Min(8192, height));
                Dpi = dpi == 0 ? 96u : dpi;
                ExceedsViewport = Width > width || Height > height;
            }

            public uint DesktopScale { get { return Math.Max(100u, Math.Min(500u, (Dpi * 100u + 48u) / 96u)); } }
            public uint DeviceScale { get { return DesktopScale < 120 ? 100u : DesktopScale < 160 ? 140u : 180u; } }
            public uint WidthMm { get { return Millimeters(Width); } }
            public uint HeightMm { get { return Millimeters(Height); } }

            private uint Millimeters(uint pixels)
            {
                return (uint)Math.Max(10, Math.Min(10000, Math.Round(25.4 * pixels / Dpi)));
            }

            public bool Matches(DisplayMode other)
            {
                return Width == other.Width && Height == other.Height && Dpi == other.Dpi;
            }

            public override string ToString()
            {
                return String.Format("{0} x {1} px at {2}%", Width, Height, DesktopScale);
            }
        }

        private DisplayMode MeasureDisplay(Control surface)
        {
            NativeRect rectangle;
            Size size = GetClientRect(surface.Handle, out rectangle)
                ? new Size(rectangle.Right - rectangle.Left, rectangle.Bottom - rectangle.Top)
                : surface.ClientSize;
            uint dpi;
            try { dpi = GetDpiForWindow(Handle); }
            catch (EntryPointNotFoundException) { dpi = 0; }
            return new DisplayMode(size.Width, size.Height, dpi);
        }

        protected override void WndProc(ref Message message)
        {
            base.WndProc(ref message);
            EventHandler changed = MonitorDpiChanged;
            if (message.Msg == WmDpiChanged && changed != null)
                changed(this, EventArgs.Empty);
        }

        private static IntPtr UseMonitorDpi()
        {
            IntPtr perMonitorV2 = new IntPtr(-4);
            try
            {
                // The RDP control creates presenter threads that inherit the process default.
                if (SetProcessDpiAwarenessContext(perMonitorV2))
                    Console.WriteLine("QA viewer process uses Per-Monitor V2 DPI.");
                else
                    Console.WriteLine("QA viewer process DPI could not be set. Win32 error {0}.", Marshal.GetLastWin32Error());
                IntPtr previous = SetThreadDpiAwarenessContext(perMonitorV2);
                return previous != IntPtr.Zero ? previous : SetThreadDpiAwarenessContext(new IntPtr(-3));
            }
            catch (EntryPointNotFoundException) { return IntPtr.Zero; }
        }

        private sealed class RdpView : AxHost
        {
            private const int DisableWallpaper = 0x00000001;
            private const uint NativeZoom = 100u;
            private static readonly Guid EventsInterface = new Guid("336D5562-EFA8-482E-8CB3-C5C0FC7A7DB6");
            private readonly Dictionary<int, Delegate> handlers = new Dictionary<int, Delegate>();
            private object eventSource;
            private System.Windows.Forms.Timer zoomTimer;
            private DisplayMode appliedDisplay;
            private bool hasAppliedDisplay;

            // MsRdpClient9NotSafeForScripting is provided by Windows.
            internal RdpView() : base("8B918B82-7985-4C24-89DF-C33AD2BBFBCD") { }

            internal string ZoomWarning { get; private set; }

            internal void ConnectChild(DisplayMode display, Action connected, Action loggedOn, Action<string> progress,
                Action<string> disconnected, Action<string> displayStatus)
            {
                string stage = BeginStage("GetOcx");
                try
                {
                    object control = GetOcx();
                    stage = BeginStage("Subscribe to IMsTscAxEvents");
                    SubscribeToConnectionEvents(control, connected, loggedOn, progress, disconnected);

                    dynamic client = control;
                    stage = BeginStage("Set Server");
                    client.Server = "localhost";
                    stage = BeginStage("Set current Windows identity");
                    using (WindowsIdentity identity = WindowsIdentity.GetCurrent())
                    {
                        string account = identity.Name;
                        int separator = account.IndexOf('\\');
                        client.Domain = separator < 0 ? String.Empty : account.Substring(0, separator);
                        client.UserName = account.Substring(separator + 1);
                    }
                    stage = BeginStage("Set DesktopWidth");
                    client.DesktopWidth = (int)display.Width;
                    stage = BeginStage("Set DesktopHeight");
                    client.DesktopHeight = (int)display.Height;
                    stage = BeginStage("Get AdvancedSettings2");
                    dynamic advanced = client.AdvancedSettings2;
                    stage = BeginStage("Set SmartSizing");
                    advanced.SmartSizing = false;
                    stage = BeginStage("Get PerformanceFlags");
                    int flags = advanced.PerformanceFlags;
                    stage = BeginStage("Set PerformanceFlags");
                    advanced.PerformanceFlags = flags & ~DisableWallpaper;
                    stage = BeginStage("Enable CredSSP support for the local RDP control");
                    client.AdvancedSettings7.EnableCredSspSupport = true;

                    stage = BeginStage("Get IMsRdpExtendedSettings");
                    IExtendedRdpSettings settings = (IExtendedRdpSettings)control;
                    object child = true;
                    stage = BeginStage("Set ConnectToChildSession");
                    Marshal.ThrowExceptionForHR(settings.PutProperty("ConnectToChildSession", ref child));
                    stage = BeginStage("Verify ConnectToChildSession");
                    Marshal.ThrowExceptionForHR(settings.GetProperty("ConnectToChildSession", out child));
                    if (!Object.Equals(child, true))
                        throw new InvalidOperationException("Windows did not select the loopback child session.");
                    SetInitialScale(settings, display, displayStatus);
                    ReadZoom(settings, "before Connect");
                    stage = BeginStage("Connect");
                    client.Connect();
                }
                catch (Exception error)
                {
                    Exception cause = error.GetBaseException();
                    disconnected(String.Format("RDP setup failed at {0}. {1} (0x{2:X}).",
                        stage, cause.GetType().Name, cause.HResult));
                }
            }

            private void VerifyZoom(IExtendedRdpSettings settings, string phase, bool setExplicitly = false)
            {
                ZoomWarning = "RDP could not confirm 100% window zoom.";
                try
                {
                    object value;
                    int result = settings.GetProperty("ZoomLevel", out value);
                    Console.WriteLine("RDP ZoomLevel {0}. Get 0x{1:X8}, value {2}.", phase, result, value ?? "unavailable");
                    if (setExplicitly || result < 0 || !Object.Equals(value, NativeZoom))
                    {
                        object zoom = NativeZoom; // Box as VT_UI4 for the RDP control.
                        result = settings.PutProperty("ZoomLevel", ref zoom);
                        Console.WriteLine("RDP ZoomLevel {0}. Set 100%, HRESULT 0x{1:X8}.", phase, result);
                        result = settings.GetProperty("ZoomLevel", out value);
                        Console.WriteLine("RDP ZoomLevel {0}. Readback 0x{1:X8}, value {2}.", phase, result, value ?? "unavailable");
                    }
                    if (result >= 0 && Object.Equals(value, NativeZoom))
                        ZoomWarning = null;
                }
                catch (Exception error)
                {
                    Console.WriteLine("RDP ZoomLevel {0} unavailable (0x{1:X8}).", phase, error.GetBaseException().HResult);
                }
            }

            private static void ReadZoom(IExtendedRdpSettings settings, string phase)
            {
                object value;
                int result = settings.GetProperty("ZoomLevel", out value);
                Console.WriteLine("RDP ZoomLevel {0}. Get 0x{1:X8}, value {2}.", phase, result, value ?? "unavailable");
            }

            private void SetInitialScale(IExtendedRdpSettings settings, DisplayMode display, Action<string> displayStatus)
            {
                Console.WriteLine("RDP initial display. {0}.", display);
                try
                {
                    object desktopScale = display.DesktopScale;
                    Marshal.ThrowExceptionForHR(settings.PutProperty("DesktopScaleFactor", ref desktopScale));
                    object deviceScale = display.DeviceScale;
                    Marshal.ThrowExceptionForHR(settings.PutProperty("DeviceScaleFactor", ref deviceScale));
                }
                catch (Exception error)
                {
                    Console.WriteLine("RDP rejected initial display scaling (0x{0:X}).", error.GetBaseException().HResult);
                    displayStatus("Guest scaling temporarily uses the RDP default.");
                }
            }

            internal string UpdateDisplay(DisplayMode display)
            {
                if (hasAppliedDisplay && appliedDisplay.Matches(display))
                    return null;

                try
                {
                    dynamic client = eventSource;
                    client.UpdateSessionDisplaySettings(display.Width, display.Height, display.WidthMm, display.HeightMm,
                        0u, display.DesktopScale, display.DeviceScale);
                    appliedDisplay = display;
                    hasAppliedDisplay = true;
                    Console.WriteLine("RDP display update requested. {0}.", display);
                    ReadZoom((IExtendedRdpSettings)eventSource, "after display update");
                    return null;
                }
                catch (Exception error)
                {
                    Console.WriteLine("RDP display update rejected (0x{0:X}).", error.GetBaseException().HResult);
                    return "Display update unavailable. Edges may scroll or crop.";
                }
            }

            private static string BeginStage(string stage)
            {
                Console.WriteLine("RDP setup. {0}.", stage);
                return stage;
            }

            private void SubscribeToConnectionEvents(object control, Action connected, Action loggedOn,
                Action<string> progress, Action<string> disconnected)
            {
                eventSource = control;
                // IMsTscAxEvents dispatch IDs from the Windows control's type library.
                Subscribe(1, new Action(delegate { progress("OnConnecting. Opening the local RDP connection."); }));
                Subscribe(2, new Action(delegate
                {
                    connected();
                    progress("OnConnected. Waiting for Windows logon.");
                }));
                Subscribe(3, new Action(delegate
                {
                    progress("OnLoginComplete. Waiting for the child session ID.");
                    // The presenter is initialized after logon. Setting zoom before Connect can crash the control.
                    if (zoomTimer == null)
                    {
                        zoomTimer = new System.Windows.Forms.Timer { Interval = 500 };
                        zoomTimer.Tick += delegate {
                            zoomTimer.Stop();
                            if (IsDisposed || ((dynamic)control).Connected != 1) return;
                            VerifyZoom((IExtendedRdpSettings)control, "after logon", true);
                            loggedOn();
                        };
                    }
                    zoomTimer.Start();
                }));
                Subscribe(4, new Action<int>(delegate(int reason)
                {
                    disconnected(String.Format("OnDisconnected. RDP reason 0x{0:X} ({0}).{1}", reason,
                        ExtendedReason(control)));
                }));
                Subscribe(10, new Action<int>(delegate(int code)
                {
                    disconnected(String.Format("OnFatalError. RDP code 0x{0:X} ({0}).", code));
                }));
                Subscribe(22, new Action<int>(delegate(int code)
                {
                    progress(String.Format("OnLogonError. Windows logon event 0x{0:X} ({0}).", code));
                }));
            }

            private void Subscribe(int id, Delegate handler)
            {
                ComEventsHelper.Combine(eventSource, EventsInterface, id, handler);
                handlers.Add(id, handler);
            }

            private static string ExtendedReason(object control)
            {
                try
                {
                    return String.Format(" Extended reason 0x{0:X}.", Convert.ToInt32(((dynamic)control).ExtendedDisconnectReason));
                }
                catch (Exception error)
                {
                    return String.Format(" Extended reason unavailable (0x{0:X}).", error.GetBaseException().HResult);
                }
            }

            protected override void Dispose(bool disposing)
            {
                if (disposing && zoomTimer != null)
                {
                    zoomTimer.Dispose();
                    zoomTimer = null;
                }
                if (disposing && eventSource != null)
                {
                    foreach (KeyValuePair<int, Delegate> item in handlers)
                        ComEventsHelper.Remove(eventSource, EventsInterface, item.Key, item.Value);
                    handlers.Clear();
                    eventSource = null;
                }
                base.Dispose(disposing);
            }
        }

        private ChildDesktop(string wallpaperPath, bool monitorDpiAvailable)
        {
            Text = "Forever XP QA Desktop";
            ClientSize = new Size(1060, 690);
            MinimumSize = new Size(230, 230);
            BackColor = Color.FromArgb(41, 58, 76);

            Label status = new Label {
                Dock = DockStyle.Fill,
                Padding = new Padding(8, 0, 8, 0),
                TextAlign = ContentAlignment.MiddleLeft,
                ForeColor = Color.WhiteSmoke,
                AutoEllipsis = true,
                UseMnemonic = false,
                Text = "Preparing to connect to the local Windows child session."
            };
            Button retry = new Button { Dock = DockStyle.Right, Width = 90, Text = "Retry", Visible = false };
            Panel footer = new Panel { Dock = DockStyle.Bottom, Height = 32 };
            footer.Controls.Add(status);
            footer.Controls.Add(retry);

            PictureBox wallpaper = new PictureBox { Dock = DockStyle.Fill, SizeMode = PictureBoxSizeMode.Zoom };
            if (!String.IsNullOrEmpty(wallpaperPath))
            {
                using (Image source = Image.FromFile(wallpaperPath))
                    wallpaper.Image = new Bitmap(source);
            }
            Panel surface = new Panel { Dock = DockStyle.Fill };
            surface.Controls.Add(wallpaper);
            Controls.Add(surface);
            Controls.Add(footer);

            System.Windows.Forms.Timer timer = new System.Windows.Forms.Timer { Interval = 500 };
            System.Windows.Forms.Timer resizeTimer = new System.Windows.Forms.Timer { Interval = 220 };
            RdpView view = null;
            bool connected = false;
            bool ready = false;
            int polls = 0;
            int? lastQueryError = null;
            string connectionStatus = status.Text;
            string displayWarning = null;
            string viewportWarning = null;
            Action refreshStatus = delegate {
                string warning = (connected && view != null ? view.ZoomWarning : null) ?? displayWarning ?? viewportWarning ??
                    (monitorDpiAvailable ? null : "Per-monitor DPI is unavailable.");
                status.Text = warning == null ? connectionStatus : warning + " " + connectionStatus;
            };
            Action<DisplayMode> checkViewport = delegate(DisplayMode display) {
                viewportWarning = display.ExceedsViewport
                    ? "RDP viewport is below its minimum size. Edges may scroll or crop."
                    : null;
            };
            Action<string> report = delegate(string message) {
                connectionStatus = message;
                refreshStatus();
                Console.WriteLine(message);
            };
            Action scheduleResize = delegate {
                if (!ready || WindowState == FormWindowState.Minimized) return;
                resizeTimer.Stop();
                resizeTimer.Start();
            };
            resizeTimer.Tick += delegate {
                resizeTimer.Stop();
                if (!ready || WindowState == FormWindowState.Minimized) return;
                DisplayMode display = MeasureDisplay(surface);
                checkViewport(display);
                displayWarning = view.UpdateDisplay(display);
                refreshStatus();
            };
            surface.SizeChanged += delegate { scheduleResize(); };
            MonitorDpiChanged += delegate { scheduleResize(); };
            ResizeEnd += delegate { scheduleResize(); };
            timer.Tick += delegate {
                uint id;
                if (WTSGetChildSessionId(out id))
                {
                    lastQueryError = null;
                    if (connected && id != UInt32.MaxValue)
                    {
                        ready = true;
                        report(String.Format("Local Windows child session {0}. Click inside to use the desktop.", id));
                        timer.Stop();
                        scheduleResize();
                        return;
                    }
                }
                else
                {
                    int error = Marshal.GetLastWin32Error();
                    if (lastQueryError != error)
                        Console.WriteLine("WTSGetChildSessionId failed with Win32 error {0}.", error);
                    lastQueryError = error;
                }
                if (++polls == 40)
                    Console.WriteLine("Windows still has not reported a child session ID.");
            };
            Action<string> disconnect = delegate(string message) {
                connected = false;
                ready = false;
                timer.Stop();
                resizeTimer.Stop();
                displayWarning = null;
                viewportWarning = null;
                wallpaper.Show();
                wallpaper.BringToFront();
                retry.Show();
                report(message);
            };
            Action start = delegate {
                retry.Hide();
                polls = 0;
                lastQueryError = null;
                displayWarning = null;
                report("Connecting to the local Windows child session. Follow any Windows Security prompt.");
                try
                {
                    if (view != null) view.Dispose();
                    view = new RdpView { Dock = DockStyle.Fill };
                    ISupportInitialize initializer = view;
                    initializer.BeginInit();
                    surface.Controls.Add(view);
                    wallpaper.BringToFront();
                    initializer.EndInit();
                    DisplayMode display = MeasureDisplay(surface);
                    checkViewport(display);
                    refreshStatus();
                    timer.Start();
                    view.ConnectChild(display, delegate { connected = true; wallpaper.Hide(); },
                        delegate { refreshStatus(); scheduleResize(); },
                        delegate(string message) { if (ready) Console.WriteLine(message); else report(message); },
                        disconnect, delegate(string warning) { displayWarning = warning; refreshStatus(); });
                }
                catch (Exception error)
                {
                    Exception cause = error.GetBaseException();
                    disconnect(String.Format("The Windows RDP control could not open. {0} (0x{1:X}).",
                        cause.GetType().Name, cause.HResult));
                }
            };
            Shown += delegate { start(); };
            retry.Click += delegate { start(); };
            FormClosed += delegate {
                timer.Dispose();
                resizeTimer.Dispose();
                if (wallpaper.Image != null) wallpaper.Image.Dispose();
            };
        }

        protected override bool ShowWithoutActivation { get { return true; } }

        private static Rectangle? ReadWindowBounds(string bounds)
        {
            if (String.IsNullOrEmpty(bounds)) return null;
            string[] parts = bounds.Split(',');
            int x, y, width, height;
            if (parts.Length != 4 || !Int32.TryParse(parts[0], out x) || !Int32.TryParse(parts[1], out y) ||
                !Int32.TryParse(parts[2], out width) || !Int32.TryParse(parts[3], out height) || width <= 0 || height <= 0)
                throw new ArgumentException("Use -WindowBounds 'x,y,width,height' with positive width and height.");
            return new Rectangle(x, y, width, height);
        }

        public static void Open(string wallpaperPath, string windowBounds)
        {
            Rectangle? bounds = ReadWindowBounds(windowBounds);
            bool enabled;
            if (!WTSIsChildSessionsEnabled(out enabled)) throw new Win32Exception();
            if (!enabled) throw new InvalidOperationException("Enable Windows child sessions first.");

            using (Mutex mutex = new Mutex(false, @"Local\ForeverXp.QaChildDesktop"))
            {
                try { if (!mutex.WaitOne(0)) return; }
                catch (AbandonedMutexException) { }
                IntPtr previousDpiContext = UseMonitorDpi();
                try
                {
                    Application.EnableVisualStyles();
                    using (ApplicationContext context = new ApplicationContext())
                    using (ChildDesktop desktop = new ChildDesktop(wallpaperPath, previousDpiContext != IntPtr.Zero))
                    {
                        desktop.FormClosed += delegate { context.ExitThread(); };
                        if (bounds.HasValue)
                        {
                            Rectangle placement = bounds.Value;
                            desktop.StartPosition = FormStartPosition.Manual;
                            desktop.Bounds = placement;
                            const uint NoZOrderOrActivation = 0x0004 | 0x0010;
                            if (!SetWindowPos(desktop.Handle, IntPtr.Zero, placement.X, placement.Y,
                                placement.Width, placement.Height, NoZOrderOrActivation))
                                Console.WriteLine("Saved viewer bounds could not be applied. Win32 error {0}.", Marshal.GetLastWin32Error());
                        }
                        desktop.Show();
                        Application.Run(context);
                    }
                }
                finally
                {
                    if (previousDpiContext != IntPtr.Zero) SetThreadDpiAwarenessContext(previousDpiContext);
                    mutex.ReleaseMutex();
                }
            }
        }
    }
}
'@

if ($WallpaperPath) {
    $WallpaperPath = (Resolve-Path -LiteralPath $WallpaperPath).ProviderPath
}
[ForeverXp.Qa.ChildDesktop]::Open($WallpaperPath, $WindowBounds)

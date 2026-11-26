[CmdletBinding()]
param(
    [Parameter(Mandatory)]
    [string]$FeedDirectory
)

$ErrorActionPreference = 'Stop'
$feed = Get-Item -LiteralPath $FeedDirectory
if ($feed -isnot [System.IO.DirectoryInfo]) {
    throw 'The Setup QA feed must be an existing directory.'
}

Add-Type -AssemblyName System.Windows.Forms, System.Drawing
if (-not ('ForeverXp.Qa.SetupViewer' -as [type])) {
    Add-Type -ReferencedAssemblies System.Windows.Forms, System.Drawing -TypeDefinition @'
using System;
using System.Drawing;
using System.IO;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Threading;
using System.Windows.Forms;

namespace ForeverXp.Qa
{
    public sealed class SetupViewer : Form
    {
        private const int WsExNoActivate = 0x08000000;
        private readonly FeedFile frame;
        private readonly FeedFile status;
        private readonly PictureBox preview = new PictureBox();
        private readonly Label caption = new Label();
        private readonly System.Windows.Forms.Timer timer = new System.Windows.Forms.Timer();

        private SetupViewer(string directory)
        {
            frame = new FeedFile(Path.Combine(directory, "frame.png"));
            status = new FeedFile(Path.Combine(directory, "status.txt"));
            Text = "Forever XP Setup QA";
            ClientSize = new Size(660, 460);
            MinimumSize = new Size(360, 220);
            BackColor = Color.FromArgb(41, 58, 76);
            Panel canvas = new Panel { Dock = DockStyle.Fill, Padding = new Padding(16) };
            preview.Dock = DockStyle.Fill;
            preview.SizeMode = PictureBoxSizeMode.Zoom;
            preview.BackColor = BackColor;
            canvas.Controls.Add(preview);
            caption.Dock = DockStyle.Bottom;
            caption.Height = 46;
            caption.Padding = new Padding(16, 4, 16, 4);
            caption.BackColor = Color.FromArgb(24, 37, 51);
            caption.ForeColor = Color.WhiteSmoke;
            caption.TextAlign = ContentAlignment.MiddleLeft;
            caption.UseMnemonic = false;
            caption.AutoEllipsis = true;
            caption.Text = "Waiting for Setup QA";
            Controls.Add(canvas);
            Controls.Add(caption);
            timer.Interval = 350;
            timer.Tick += delegate { RefreshFeed(); };
        }

        protected override bool ShowWithoutActivation { get { return true; } }

        protected override void WndProc(ref Message message)
        {
            if (message.Msg == 0x0021) // WM_MOUSEACTIVATE
            {
                message.Result = new IntPtr(3); // MA_NOACTIVATE, allow the click through.
                return;
            }
            base.WndProc(ref message);
        }

        protected override CreateParams CreateParams
        {
            get
            {
                CreateParams settings = base.CreateParams;
                settings.ExStyle |= WsExNoActivate;
                return settings;
            }
        }

        public static bool Run(string directory)
        {
            string pathKey = directory.TrimEnd(Path.DirectorySeparatorChar, Path.AltDirectorySeparatorChar)
                .ToUpperInvariant();
            string digest;
            using (SHA256 hash = SHA256.Create())
                digest = BitConverter.ToString(hash.ComputeHash(Encoding.UTF8.GetBytes(pathKey)));
            using (Mutex mutex = new Mutex(false, @"Local\ForeverXP.SetupQaViewer." + digest))
            {
                try { if (!mutex.WaitOne(0)) return false; }
                catch (AbandonedMutexException) { }
                try
                {
                    Application.EnableVisualStyles();
                    using (ApplicationContext context = new ApplicationContext())
                    using (SetupViewer viewer = new SetupViewer(directory))
                    {
                        viewer.FormClosed += delegate { context.ExitThread(); };
                        viewer.Show();
                        Application.Run(context);
                    }
                    return true;
                }
                finally { mutex.ReleaseMutex(); }
            }
        }

        protected override void OnShown(EventArgs e)
        {
            base.OnShown(e);
            RefreshFeed();
            timer.Start();
        }

        private void RefreshFeed()
        {
            if (WindowState == FormWindowState.Minimized) return;
            string nextStatus = status.Read(delegate(Stream stream)
            {
                using (StreamReader reader = new StreamReader(stream, Encoding.UTF8))
                    return reader.ReadToEnd().TrimEnd();
            });
            if (!String.IsNullOrWhiteSpace(nextStatus)) caption.Text = nextStatus;

            Bitmap nextFrame = frame.Read<Bitmap>(CopyFrame);
            if (nextFrame != null)
            {
                Image previous = preview.Image;
                preview.Image = nextFrame;
                if (previous != null) previous.Dispose();
            }
        }

        private static Bitmap CopyFrame(Stream stream)
        {
            try
            {
                using (Image image = Image.FromStream(stream, false, true))
                    return new Bitmap(image);
            }
            catch (ArgumentException) { return null; }
            catch (ExternalException) { return null; }
            // GDI+ also reports malformed image data this way.
            catch (OutOfMemoryException) { return null; }
        }

        protected override void Dispose(bool disposing)
        {
            if (disposing)
            {
                timer.Dispose();
                Image image = preview.Image;
                preview.Image = null;
                if (image != null) image.Dispose();
            }
            base.Dispose(disposing);
        }

        private sealed class FeedFile
        {
            private readonly string path;
            private DateTime lastWrite;
            private long lastLength = -1;

            public FeedFile(string path) { this.path = path; }

            public T Read<T>(Func<Stream, T> read) where T : class
            {
                try
                {
                    FileInfo file = new FileInfo(path);
                    if (!file.Exists || (file.LastWriteTimeUtc == lastWrite && file.Length == lastLength))
                        return null;
                    using (FileStream stream = File.Open(path, FileMode.Open, FileAccess.Read,
                        FileShare.ReadWrite | FileShare.Delete))
                    {
                        T value = read(stream);
                        lastWrite = file.LastWriteTimeUtc;
                        lastLength = file.Length;
                        return value;
                    }
                }
                catch (IOException) { }
                catch (UnauthorizedAccessException) { }
                return null;
            }
        }
    }
}
'@
}

if (-not [ForeverXp.Qa.SetupViewer]::Run($feed.FullName)) {
    Write-Host 'A Setup QA viewer is already open for this feed.'
}

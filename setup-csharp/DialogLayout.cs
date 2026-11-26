using System.Text;

namespace ForeverXp.Setup;

internal static class DialogLayout
{
    internal const int Cancel = 2;
    internal const int Browse = 100, Code = 102, Install = 103, FolderPath = 104, Tracker = 105;
    internal const int Account = 108, ChannelCombo = 110, CharacterList = 111;
    internal const int Notice = 114, Doctor = 122, Heading = 123;
    internal const int RunAtStartup = 125, RunInBackground = 126, AutoUpdate = 127;
    internal const int Quit = 128, Server = 129, ClientVersion = 131, ClientUpdate = 134, ShowTrayIcon = 135;
    internal const int FolderState = 145, ClientState = 146, TrackerState = 147, ServerState = 148, DiscordState = 149;
    internal const int ReadinessState = 150, Report = 152, Copy = 153, DoctorNotice = 155, LinkedAs = 156;
    internal const int LinkAnother = 157, StatusGroup = 163, BoardGroup = 164, CharacterGroup = 165;
    internal const int BoardScroll = 166, CharacterScroll = 167, CharacterHint = 169, AddCharacter = 170;
    internal const int BackgroundWarning = 171, UsageRam = 172, UsageCpu = 173;
    internal const int RowSlots = 3, BoardRowStart = 200, BoardStride = 4, CharacterRowStart = 240, CharacterStride = 5;
    internal const short BoardY = 36, BoardHeight = 73, BoardRowHeight = 11;
    internal const short CharactersY = 114, CharactersHeight = 67, CharacterRowY = CharactersY + 11, CharacterRowHeight = 12;
    internal const short CharacterHintY = CharactersY + 13, CharacterAddY = CharactersY + 51, NoticeHeight = 15;
    internal const short BackgroundWarningHeight = 11;

    internal enum Page { Main, Doctor, Details, Usage }

    internal static byte[] Create(Page page = Page.Main, string mainTitle = Program.Title)
    {
        const ushort button = 0x80, edit = 0x81, label = 0x82, scrollbar = 0x84, combo = 0x85;
        const uint tab = 0x10000, dropdown = tab | 0x200003, check = tab | 3, dot = 0x0D;
        const uint codeEdit = tab | 0x800080;
        using var template = new MemoryStream();
        using var writer = new BinaryWriter(template, Encoding.Unicode);
        ushort count = 0;

        switch (page)
        {
            case Page.Main:
                Header(mainTitle, 316, 201, 0x90CA0840, 0x00040000);
                Control(StatusGroup, button, "Status", 12, 5, 188, 26, 7); // BS_GROUPBOX
                Control(ReadinessState, label, "", 22, 13, 10, 12, dot);
                Control(BoardGroup, button, "Channel Links", 12, BoardY, 292, BoardHeight, 7);
                Control(LinkedAs, label, "", 22, BoardY + 10, 264, 11, 0x4000);
                Control(Code, edit, "", 22, BoardY + 21, 202, 12, codeEdit);
                Control(LinkAnother, button, "&Link Channel", 230, BoardY + 21, 60, 12, tab);
                for (int slot = 0; slot < RowSlots; slot++)
                {
                    int id = BoardRowStart + slot * BoardStride;
                    short y = (short)(BoardY + 37 + slot * BoardRowHeight);
                    Control(id, label, "", 22, y, 189, 11, 0x4000, visible: false);
                    Control(id + 1, button, "↑", 215, y, 16, 11, tab, visible: false);
                    Control(id + 2, button, "↓", 233, y, 16, 11, tab, visible: false);
                    Control(id + 3, button, "Unlink", 251, y, 39, 11, tab, visible: false);
                }
                Control(BoardScroll, scrollbar, "", 293, BoardY + 37, 9, 33, tab | 1, visible: false);

                Control(CharacterGroup, button, "Characters", 12, CharactersY, 292, CharactersHeight, 7);
                Control(CharacterHint, label, "", 22, CharacterHintY, 264, 11, visible: false);
                for (int slot = 0; slot < RowSlots; slot++)
                {
                    int id = CharacterRowStart + slot * CharacterStride;
                    short y = (short)(CharacterRowY + slot * CharacterRowHeight);
                    Control(id, combo, "", 22, y, 97, 68, dropdown, visible: false);
                    Control(id + 1, combo, "", 120, y, 91, 69, dropdown, visible: false);
                    Control(id + 2, button, "↑", 215, y, 16, 11, tab, visible: false);
                    Control(id + 3, button, "↓", 233, y, 16, 11, tab, visible: false);
                    Control(id + 4, button, "Remove", 251, y, 39, 11, tab, visible: false);
                }
                Control(CharacterScroll, scrollbar, "", 293, CharacterRowY, 9, 35, tab | 1, visible: false);
                Control(CharacterList, combo, "", 22, CharacterAddY, 97, 68, dropdown, visible: false);
                Control(ChannelCombo, combo, "", 120, CharacterAddY, 91, 69, dropdown, visible: false);
                Control(AddCharacter, button, "&Add", 251, CharacterAddY - 2, 39, 14, tab, visible: false);

                Control(Doctor, button, "Run &Doctor", 139, 13, 52, 12, tab);
                Control(RunAtStartup, button, "Start with &Windows", 210, 8, 94, 9, check);
                Control(RunInBackground, button, "Run in &background", 210, 17, 94, 9, check);
                Control(AutoUpdate, button, "&Auto-update", 210, 26, 94, 9, check);
                Control(Notice, label, "", 12, CharactersY + CharactersHeight + 4, 292, NoticeHeight);
                Control(BackgroundWarning, label, "Keep this window open to sync XP.",
                    12, CharactersY + CharactersHeight + 4 + NoticeHeight, 292, BackgroundWarningHeight, visible: false);
                Control(Heading, edit, "err: checking", 34, 15, 98, 11, tab | 0x0800); // Read-only, no border.
                break;
            case Page.Doctor:
                Header("Forever XP Doctor", 350, 188, 0x90C80840, 0);
                Control(Report, edit, "", 10, 9, 330, 119, tab | 0xA00944);
                Control(DoctorNotice, label, "", 10, 132, 330, 17);
                Control(Copy, button, "&Copy again", 10, 150, 69, 15, tab);
                Control(Browse, button, "&Browse WoW…", 85, 150, 79, 15, tab);
                Control(Install, button, "&Repair tracker", 170, 150, 80, 15, tab, visible: false);
                Control(ClientUpdate, button, "Update Setu&p", 256, 150, 84, 15, tab, visible: false);
                Control(ShowTrayIcon, button, "Show &tray icon", 10, 170, 130, 13, check);
                Control(Quit, button, "&Quit", 170, 169, 80, 15, tab);
                Control(Cancel, button, "Close", 256, 169, 84, 15, tab | 1);
                break;
            case Page.Details:
                Header("", 292, 85, 0x80800040, 0x08000080);
                Row(6, 140, "WoW folder", FolderState, FolderPath, 0x8000);
                Row(21, 141, "Client", ClientState, ClientVersion);
                Row(36, 142, "Tracker", TrackerState, Tracker);
                Row(51, 143, "Server", ServerState, Server);
                Row(66, 144, "Discord", DiscordState, Account);
                break;
            case Page.Usage:
                Header("", 124, 43, 0x80800040, 0x08000080);
                Control(174, label, "Recent median usage", 7, 4, 111, 11);
                Control(UsageRam, label, "", 7, 16, 111, 11);
                Control(UsageCpu, label, "", 7, 28, 111, 11);
                break;
        }

        template.Position = 8;
        writer.Write(count);
        return template.ToArray();

        void Header(string title, short width, short height, uint style, uint extendedStyle)
        {
            writer.Write(style);
            writer.Write(extendedStyle);
            writer.Write((ushort)0);
            Coordinates(0, 0, width, height);
            writer.Write((ushort)0); // No menu.
            writer.Write((ushort)0); // Standard dialog class.
            Wide(title);
            writer.Write((ushort)9);
            Wide("Segoe UI");
        }

        void Row(short y, int labelId, string caption, int state, int value, uint style = 0x4000)
        {
            Control(labelId, label, caption, 8, y, 50, 11);
            Control(state, label, "", 61, y, 10, 11, dot);
            Control(value, label, "", 77, y, 207, 11, style);
        }

        void Wide(string value)
        {
            writer.Write(Encoding.Unicode.GetBytes(value));
            writer.Write((ushort)0);
        }

        void Coordinates(short x, short y, short width, short height)
        {
            writer.Write(x);
            writer.Write(y);
            writer.Write(width);
            writer.Write(height);
        }

        void Control(int id, ushort type, string text, short x, short y, short width, short height,
            uint style = 0, bool visible = true)
        {
            while (template.Position % 4 != 0)
                writer.Write((byte)0);
            writer.Write(style | (visible ? 0x50000000u : 0x40000000u) | (type == label ? 0x80u : 0));
            writer.Write(0u);
            Coordinates(x, y, width, height);
            writer.Write((ushort)id);
            writer.Write(ushort.MaxValue);
            writer.Write(type);
            Wide(text);
            writer.Write((ushort)0);
            count++;
        }
    }
}

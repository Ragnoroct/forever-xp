using System.Runtime.InteropServices;
using static ForeverXp.Setup.DialogLayout;

namespace ForeverXp.Setup;

internal sealed partial class SetupDialog
{
    private readonly SharingOrder order = client.CreateSharingOrder();
    private readonly Dictionary<string, AssignmentDraft> assignmentDrafts = new(StringComparer.Ordinal);
    private IReadOnlyList<LinkedChannel> linkedBoards = [];
    private IReadOnlyList<LinkedChannel> channels = [];
    private IReadOnlyList<Choice> choices = [];
    private IReadOnlyList<Choice> sharedCharacters = [];
    private IReadOnlyList<Choice> unsharedCharacters = [];
    private string? addCharacterId, addChannelId;
    private (string OriginalId, AssignmentDraft Draft, string[] Order)? unconfirmedReplacement;
    private int boardOffset, characterOffset, pendingSharingFocus;
    private bool noticeVisible, initialFocusConsidered, savingAssignment;
    private uint? initialInputStamp;
    private (int Boards, int Characters, bool Add, bool Footer, bool BackgroundWarning, uint Dpi, bool Themed)? sharingLayout;
    private bool SharingConfigured => sharedCharacters.Count != 0;
    private bool Linking => identity is null || (channelsLoaded && linkedBoards.Count == 0);
    private bool CanChangeAssignments => CanLinkChannel && identity is not null && channelsLoaded && !savingAssignment;
    private bool CanReplaceCharacters => server is { CharacterReplacement: true };
    private bool CanOfferAdd => channels.Count > 0 && unsharedCharacters.Count > 0;

    private sealed record AssignmentDraft(string CharacterId, string ChannelId, string OriginalChannelId);

    private void InitializeSharing()
    {
        initialInputStamp = LastInputStamp();
        Native.SendText(window, Code, 0x1501, 1, settings.IsolatedQa ? "Paste sample code" : "Paste channel code");
        Native.Send(window, Code, 0x00C5, 64, 0);
        uint dpi = Math.Max(Native.GetDpiForWindow(window), 96u);
        Native.Send(window, CharacterList, Native.ComboDropWidth, 186 * dpi / 96, 0);
        Native.Send(window, ChannelCombo, Native.ComboDropWidth, 186 * dpi / 96, 0);
        for (int slot = 0; slot < RowSlots; slot++)
        {
            int row = CharacterRowStart + slot * CharacterStride;
            Native.Send(window, row, Native.ComboDropWidth, 186 * dpi / 96, 0);
            Native.Send(window, row + 1, Native.ComboDropWidth, 186 * dpi / 96, 0);
        }
        RenderSharing();
    }

    private bool HandleSharingCommand(int id, int notification)
    {
        if (id == Code && notification is 0x0100 or 0x0200) // EN_SETFOCUS / EN_KILLFOCUS
        {
            if (notification == 0x0200)
                Native.Send(window, LinkAnother, 0x00F4, 0, 1); // BM_SETSTYLE / BS_PUSHBUTTON
            _ = SetDialogDefault(window, 0x0401, notification == 0x0100 ? (nuint)LinkAnother : 0, 0); // DM_SETDEFID
            return true;
        }
        if (notification == 1 && id is CharacterList or ChannelCombo)
        {
            addCharacterId = ItemAt(unsharedCharacters, ComboSelection(CharacterList) - 1)?.Id;
            addChannelId = ItemAt(channels, ComboSelection(ChannelCombo) - 1)?.Id;
            SetNotice("");
            UpdateSharingControls();
            return true;
        }
        int boardSlot = (id - BoardRowStart) / BoardStride;
        int characterSlot = (id - CharacterRowStart) / CharacterStride;
        if (id >= CharacterRowStart && characterSlot < RowSlots && notification == 1 &&
            (id - CharacterRowStart) % CharacterStride is 0 or 1 && CanChangeAssignments &&
            ItemAt(sharedCharacters, characterOffset + characterSlot) is { ChannelId: { } originalChannel } changed)
        {
            int row = CharacterRowStart + characterSlot * CharacterStride;
            string selectedCharacter = CanReplaceCharacters
                ? ItemAt(unsharedCharacters, ComboSelection(row) - 1)?.Id ?? changed.Id : changed.Id;
            string destination = ItemAt(channels, ComboSelection(row + 1))?.Id ?? originalChannel;
            if (selectedCharacter == changed.Id && destination == originalChannel)
                assignmentDrafts.Remove(changed.Id);
            else
                assignmentDrafts[changed.Id] = new(selectedCharacter, destination, originalChannel);
            SetNotice("");
            UpdateSharingControls();
            return true;
        }
        if (notification != 0 || UserActionInProgress)
            return false;
        if (id == LinkAnother && CanLinkChannel)
        {
            string entered = ReadCode();
            Begin(() => PairAsync(entered));
            return true;
        }
        if (id == AddCharacter && CanChangeAssignments && addCharacterId is { } characterId && addChannelId is { } channelId)
        {
            Begin(() => SaveAssignmentAsync(characterId, originalChannel: null, channelId));
            return true;
        }
        if (id >= BoardRowStart && boardSlot < RowSlots && ItemAt(linkedBoards, boardOffset + boardSlot) is { } board)
        {
            int action = (id - BoardRowStart) % BoardStride;
            if (action is 1 or 2)
                MoveBoard(boardSlot, action == 1 ? -1 : 1);
            else if (action == 3 && CanLinkChannel)
                Begin(() => UnlinkAsync(board));
            return action != 0;
        }
        if (id >= CharacterRowStart && characterSlot < RowSlots && ItemAt(sharedCharacters, characterOffset + characterSlot) is { } character)
        {
            int action = (id - CharacterRowStart) % CharacterStride;
            if (action is 2 or 3)
                MoveCharacter(characterSlot, action == 2 ? -1 : 1);
            else if (action == 4 && CanChangeAssignments)
            {
                assignmentDrafts.TryGetValue(character.Id, out var draft);
                if (CanApplyAssignment(character, draft))
                    Begin(() => SaveAssignmentAsync(character.Id, character.ChannelId, draft?.ChannelId, draft));
            }
            return action >= 2;
        }
        return false;
    }

    private async Task PairAsync(string entered)
    {
        string code = entered.Trim();
        if (code.Replace("-", "", StringComparison.Ordinal).Length != 16)
        {
            SetNotice(settings.IsolatedQa ? "Paste a sample code." : "Paste the one-time code from Discord.");
            return;
        }
        SetNotice("Checking the code…");
        pairing = true;
        try
        {
            await ProbeServer();
            if (!CanLinkChannel)
            {
                SetNotice("");
                return;
            }
            var linked = await client.LinkChannelAsync(code, identity, lifetime.Token);
            if (ReadCode() == entered)
                Set(Code, "");
            identity = linked.Identity;
            ShowAccount();
            SetNotice("");
            try
            {
                client.SaveLink(linked.Identity);
            }
            catch (Exception)
            {
                SetNotice("Windows couldn’t remember the link. It will last for this session.");
            }
            nextChannelCheck = 0;
            refreshRequested = true;
        }
        catch (LinkRejectedException)
        {
            SetNotice(settings.IsolatedQa ? "Use a sample code in this test window."
                : "This server couldn’t verify the link. Get a fresh code from its Discord board.");
        }
        catch (ChannelLinkForbiddenException)
        {
            SetNotice(identity is null ? "Check that your Discord account can view this board."
                : "Use a code from your linked Discord account and check channel access.");
        }
        catch (Exception) when (!closing)
        {
            SetNotice("Couldn’t link the channel. Check the connection and try again.");
        }
        finally
        {
            pairing = false;
            FinishCloseIfRequested();
        }
    }

    private bool CanApplyAssignment(Choice? character, AssignmentDraft? draft) =>
        character is not null && (draft is null || draft.CharacterId == character.Id || CanReplaceCharacters);

    private async Task SaveAssignmentAsync(string characterId, string? originalChannel, string? channelId, AssignmentDraft? draft = null)
    {
        if (identity is not { } link)
            return;
        if (!CanChangeAssignments)
        {
            SetNotice("Couldn’t save sharing. Check your Discord channel access and try again.");
            return;
        }
        string? replacementId = draft is not null && draft.CharacterId != characterId ? draft.CharacterId : null;
        if (!choices.Any(item => item.Id == characterId && item.ChannelId == originalChannel) ||
            (channelId is not null && !channels.Any(item => item.Id == channelId)) ||
            (replacementId is not null && (!CanReplaceCharacters || !unsharedCharacters.Any(item => item.Id == replacementId))))
        {
            SetNotice("Sharing changed. Check your selected character and channel.");
            return;
        }
        savingAssignment = true;
        UpdateSharingControls();
        SetNotice("Saving sharing choice…");
        try
        {
            await client.SetAssignmentAsync(link, characterId, channelId, lifetime.Token,
                replacementId, replacementId is null ? null : draft!.OriginalChannelId);
        }
        catch (LinkRejectedException)
        {
            ResetLink();
            return;
        }
        catch (ChannelAssignmentConflictException)
        {
            if (replacementId is null)
                SetNotice("Link this character’s current board before changing where it’s shared.");
            else
            {
                assignmentDrafts.Remove(characterId);
                RenderSharing();
                SetNotice("Sharing changed. Choose another saved character or link its current board.");
                nextChannelCheck = 0;
                refreshRequested = true;
            }
            return;
        }
        catch (Exception error) when (!closing)
        {
            if (replacementId is not null &&
                error is (HttpRequestException { StatusCode: null } or IOException or OperationCanceledException))
            {
                unconfirmedReplacement = (characterId, draft!, sharedCharacters.Select(item => item.Id).ToArray());
                nextChannelCheck = 0;
                refreshRequested = true;
                SetNotice("The server response was interrupted. Checking whether sharing changed…");
            }
            else
                SetNotice("Couldn’t save sharing. Check your Discord channel access and try again.");
            return;
        }
        finally
        {
            savingAssignment = false;
        }
        bool added = originalChannel is null;
        bool changedAddDraft = added && addCharacterId != characterId;
        if (added && !changedAddDraft)
            addCharacterId = null;
        var before = IndexOf(sharedCharacters, item => item.Id == characterId);
        string sharedId = replacementId ?? characterId;
        SetNotice(channelId is null ? "Character sharing stopped." : "");
        if (replacementId is not null)
        {
            if (unconfirmedReplacement?.OriginalId == characterId)
                unconfirmedReplacement = null;
            SaveOrder(isChannels: false, sharedCharacters.Select(item => item.Id == characterId ? replacementId : item.Id));
        }
        assignmentDrafts.Remove(characterId);
        ApplyLists(linkedBoards, choices.Select(item => item.Id == sharedId ? item with { ChannelId = channelId } :
            item.Id == characterId ? item with { ChannelId = null } : item).ToArray());
        if (channelId is null)
            pendingSharingFocus = sharedCharacters.Count == 0 ? CharacterList : RevealCharacter(Math.Max(0, Math.Min(before, sharedCharacters.Count - 1)));
        else if (!changedAddDraft)
            pendingSharingFocus = RevealCharacter(IndexOf(sharedCharacters, item => item.Id == sharedId));
        refreshRequested = true;
    }

    private void ReconcileReplacement(IReadOnlyList<LinkedChannel> refreshed, IReadOnlyList<Choice> characters)
    {
        if (unconfirmedReplacement is not { } pending ||
            !refreshed.Any(board => board.Available && board.Id == pending.Draft.OriginalChannelId) ||
            !refreshed.Any(board => board.Available && board.Id == pending.Draft.ChannelId) ||
            characters.FirstOrDefault(item => item.Id == pending.OriginalId) is not { } original ||
            characters.FirstOrDefault(item => item.Id == pending.Draft.CharacterId) is not { } replacement)
            return;

        unconfirmedReplacement = null;
        if (original.ChannelId is not null || replacement.ChannelId != pending.Draft.ChannelId)
        {
            SetNotice("Sharing could not be confirmed. Check your selections before trying again.");
            return;
        }

        var currentOrder = sharedCharacters.Any(item => item.Id == pending.OriginalId)
            ? sharedCharacters.Select(item => item.Id) : pending.Order;
        SetNotice("");
        SaveOrder(isChannels: false, currentOrder.Select(id => id == pending.OriginalId ? pending.Draft.CharacterId : id));
    }

    private async Task UnlinkAsync(LinkedChannel board)
    {
        if (!CanLinkChannel || identity is not { } link || !linkedBoards.Any(item => item.Id == board.Id) ||
            Native.MessageBox(window, $"Unlink {BoardLabel(board)} from this PC?\n\n" +
            "To clear a character’s existing assignment, remove that character’s sharing first.", "Unlink channel", 0x124) != 6)
            return;
        try
        {
            await client.UnlinkChannelAsync(link, board.Id, lifetime.Token);
        }
        catch (LinkRejectedException)
        {
            ResetLink();
            return;
        }
        catch (Exception) when (!closing)
        {
            SetNotice("Couldn’t unlink the channel. Check the connection and try again.");
            return;
        }
        client.ResetSyncState();
        ApplyLists(linkedBoards.Where(item => item.Id != board.Id).ToArray(), choices.Select(choice =>
            choice.ChannelId == board.Id ? choice with { ChannelId = null } : choice).ToArray());
        pendingSharingFocus = Code;
        SetNotice("Channel unlinked from this PC.");
        nextChannelCheck = 0;
        refreshRequested = true;
    }

    private void ApplyLists(IReadOnlyList<LinkedChannel> refreshed, IReadOnlyList<Choice> characters)
    {
        var orderedBoards = order.Apply(refreshed, board => board.Id, isChannels: true);
        if (channelsLoaded && linkedBoards.SequenceEqual(orderedBoards) && choices.SequenceEqual(characters))
            return;
        linkedBoards = orderedBoards;
        channels = linkedBoards.Where(board => board.Available).ToArray();
        channelsLoaded = true;
        choices = characters;
        sharedCharacters = order.Apply(choices.Where(item => item.ChannelId is not null).ToArray(), item => item.Id, isChannels: false);
        unsharedCharacters = choices.Where(item => item.ChannelId is null).ToArray();
        foreach (string id in assignmentDrafts.Keys.ToArray())
        {
            var current = sharedCharacters.FirstOrDefault(item => item.Id == id);
            var draft = assignmentDrafts[id];
            if (current?.ChannelId != draft.OriginalChannelId || !channels.Any(board => board.Id == draft.ChannelId) ||
                (draft.CharacterId != id && !unsharedCharacters.Any(item => item.Id == draft.CharacterId)))
                assignmentDrafts.Remove(id);
        }
        RenderSharing();
        ShowAccount();
    }

    private void ResetSharingLists()
    {
        linkedBoards = channels = [];
        choices = sharedCharacters = unsharedCharacters = [];
        assignmentDrafts.Clear();
        unconfirmedReplacement = null;
        addCharacterId = addChannelId = null;
        boardOffset = characterOffset = 0;
        RenderSharing();
    }

    private void RenderSharing()
    {
        boardOffset = Math.Clamp(boardOffset, 0, Math.Max(0, linkedBoards.Count - RowSlots));
        characterOffset = Math.Clamp(characterOffset, 0, Math.Max(0, sharedCharacters.Count - RowSlots));
        for (int slot = 0; slot < RowSlots; slot++)
        {
            int boardId = BoardRowStart + slot * BoardStride;
            if (ItemAt(linkedBoards, boardOffset + slot) is { } board)
                Set(boardId, BoardLabel(board));

            int characterId = CharacterRowStart + slot * CharacterStride;
            if (ItemAt(sharedCharacters, characterOffset + slot) is { } character)
            {
                assignmentDrafts.TryGetValue(character.Id, out var draft);
                int replacement = IndexOf(unsharedCharacters, item => item.Id == draft?.CharacterId);
                FillCombo(characterId, unsharedCharacters.Select(item => item.Name).Prepend(character.Name), replacement + 1);
                string? destination = draft?.ChannelId ?? character.ChannelId;
                FillCombo(characterId + 1, channels.Select(BoardLabel), IndexOf(channels, item => item.Id == destination));
            }
        }
        int addCharacterIndex = IndexOf(unsharedCharacters, item => item.Id == addCharacterId);
        if (addCharacterIndex < 0)
            addCharacterId = null;
        int addChannelIndex = IndexOf(channels, item => item.Id == addChannelId);
        if (addChannelIndex < 0 && channels.Count == 1)
            addChannelIndex = 0;
        addChannelId = ItemAt(channels, addChannelIndex)?.Id;
        FillCombo(CharacterList, unsharedCharacters.Select(item => item.Name).Prepend("Choose character"), addCharacterIndex + 1);
        FillCombo(ChannelCombo, channels.Select(BoardLabel).Prepend("Choose channel"), addChannelIndex + 1);
        ConfigureScroll(BoardScroll, linkedBoards.Count, boardOffset);
        ConfigureScroll(CharacterScroll, sharedCharacters.Count, characterOffset);
        UpdateSharingControls();
    }

    private void UpdateSharingControls()
    {
        Enable(Code, CanLinkChannel);
        Enable(LinkAnother, !UserActionInProgress && CanLinkChannel);
        for (int slot = 0; slot < RowSlots; slot++)
        {
            int boardId = BoardRowStart + slot * BoardStride, boardIndex = boardOffset + slot;
            bool hasBoard = boardIndex < linkedBoards.Count;
            Show(boardId, hasBoard);
            Show(boardId + 3, hasBoard);
            Enable(boardId + 3, !UserActionInProgress && CanLinkChannel);
            ShowOrderButtons(boardId + 1, hasBoard, boardIndex, linkedBoards.Count);

            int characterId = CharacterRowStart + slot * CharacterStride, characterIndex = characterOffset + slot;
            var character = ItemAt(sharedCharacters, characterIndex);
            bool hasCharacter = character is not null;
            Show(characterId, hasCharacter);
            Show(characterId + 1, hasCharacter);
            Show(characterId + 4, hasCharacter);
            var draft = character is null ? null : assignmentDrafts.GetValueOrDefault(character.Id);
            Enable(characterId, hasCharacter && CanChangeAssignments && CanReplaceCharacters);
            Enable(characterId + 1, hasCharacter && CanChangeAssignments);
            Enable(characterId + 4, !UserActionInProgress && CanChangeAssignments && CanApplyAssignment(character, draft));
            Set(characterId + 4, draft is null ? "Remove" : "Apply");
            ShowOrderButtons(characterId + 2, hasCharacter, characterIndex, sharedCharacters.Count);
        }
        bool canAdd = CanOfferAdd;
        Show(CharacterList, canAdd);
        Show(ChannelCombo, canAdd);
        Show(AddCharacter, canAdd);
        Enable(CharacterList, CanChangeAssignments);
        Enable(ChannelCombo, CanChangeAssignments);
        Enable(AddCharacter, !UserActionInProgress && CanChangeAssignments && addCharacterId is not null && addChannelId is not null);
        string hint = identity is null || (channelsLoaded && linkedBoards.Count == 0) ? "Link a channel to share a character." :
            !channelsLoaded ? "Checking linked channels…" : channels.Count == 0 ? "No linked channels are available for sharing." :
            choices.Count == 0 ? "Log in to WoW and type /reload to save a character." : "";
        Set(CharacterHint, hint);
        Show(CharacterHint, hint.Length != 0);
        LayoutSharing();

        if (!initialFocusConsidered && CanLinkChannel)
        {
            initialFocusConsidered = true;
            if (identity is null && initialInputStamp is uint stamp && LastInputStamp() == stamp &&
                GetFocus() == Native.GetDlgItem(window, Doctor))
                FocusSharing(Code);
        }

        if (!busy && !refreshRequested && pendingSharingFocus != 0)
        {
            FocusSharing(pendingSharingFocus);
            pendingSharingFocus = 0;
        }
    }

    private void LayoutSharing(bool force = false)
    {
        int boards = Math.Min(RowSlots, linkedBoards.Count);
        int characters = Math.Min(RowSlots, sharedCharacters.Count);
        bool themed = IsThemeActive() != 0 && IsAppThemed() != 0;
        bool warn = !settings.RunInBackground;
        var layout = (boards, characters, CanOfferAdd, noticeVisible, warn, Native.GetDpiForWindow(window), themed);
        if (window == 0 || IsIconic(window) != 0 || (!force && sharingLayout == layout))
            return;

        var units = new DialogRectangle { Right = 1, Bottom = 8 };
        Native.Point origin = default;
        if (MapDialogRect(window, ref units) == 0 || ClientToScreen(window, ref origin) == 0 ||
            GetClientRect(window, out var clientBounds) == 0 || GetWindowRect(window, out var bounds) == 0)
            return;
        int Pixels(int dialogUnits) => (dialogUnits * units.Bottom + 4) / 8;

        int boardTrim = (RowSlots - boards) * BoardRowHeight;
        int characterTrim = (RowSlots - characters) * CharacterRowHeight;
        int characterHeight = CanOfferAdd ? CharactersHeight - characterTrim : Math.Max(29, 14 + characters * CharacterRowHeight);
        int charactersBottom = CharactersY - boardTrim + characterHeight;
        int footerY = charactersBottom + 4;
        int warningY = footerY + (noticeVisible ? NoticeHeight : 0);
        int clientHeight = Pixels(warn ? warningY + BackgroundWarningHeight + 1 :
            noticeVisible ? warningY + 1 : charactersBottom + 6);
        sharingLayout = layout;

        Place(BoardGroup, BoardY, BoardHeight - boardTrim);
        Place(CharacterGroup, CharactersY - boardTrim, characterHeight);
        Place(CharacterHint, CharacterHintY - boardTrim);
        Place(CharacterScroll, CharacterRowY - boardTrim);
        for (int slot = 0; slot < RowSlots; slot++)
        {
            int first = CharacterRowStart + slot * CharacterStride;
            int rowY = CharacterRowY - boardTrim + slot * CharacterRowHeight;
            for (int control = first; control < first + CharacterStride; control++)
                Place(control, rowY);
        }
        int addY = CharacterAddY - boardTrim - characterTrim;
        Place(CharacterList, addY);
        Place(ChannelCombo, addY);
        Place(AddCharacter, addY - 2);
        Place(Notice, footerY);
        Place(BackgroundWarning, warningY);
        Native.SetControlVisible(Native.GetDlgItem(window, BackgroundWarning), warn);
        if (clientHeight != clientBounds.Bottom)
            _ = SetWindowPos(window, 0, 0, 0, bounds.Right - bounds.Left,
                clientHeight + bounds.Bottom - bounds.Top - clientBounds.Bottom, 0x0016); // Keep screen position and focus.

        // The themed pushbutton paints its top and bottom one physical pixel inside its HWND.
        var edit = Native.GetDlgItem(window, Code);
        if (GetWindowRect(edit, out var editBounds) != 0 &&
            GetWindowRect(Native.GetDlgItem(window, LinkAnother), out var buttonBounds) != 0)
        {
            int inset = themed ? 1 : 0;
            int top = buttonBounds.Top + inset, bottom = buttonBounds.Bottom - inset;
            if (editBounds.Top != top || editBounds.Bottom != bottom)
                _ = SetWindowPos(edit, 0, editBounds.Left - origin.X, top - origin.Y,
                    editBounds.Right - editBounds.Left, bottom - top, 0x0014);
        }
        _ = InvalidateRect(Native.GetDlgItem(window, Heading), 0, 1);

        void Place(int id, int y, int? height = null)
        {
            nint child = Native.GetDlgItem(window, id);
            if (GetWindowRect(child, out var rectangle) == 0)
                return;
            _ = SetWindowPos(child, 0, rectangle.Left - origin.X, Pixels(y), rectangle.Right - rectangle.Left,
                height is int size ? Pixels(size) : 0, height.HasValue ? 0x0014u : 0x0015u);
        }
    }

    private void ShowOrderButtons(int first, bool visible, int index, int count)
    {
        Show(first, visible && count > 1);
        Show(first + 1, visible && count > 1);
        Enable(first, !UserActionInProgress && index > 0);
        Enable(first + 1, !UserActionInProgress && index + 1 < count);
    }

    private void MoveBoard(int slot, int direction)
    {
        int index = boardOffset + slot, target = index + direction;
        if (target < 0 || target >= linkedBoards.Count)
            return;
        var moved = ShiftRow(linkedBoards, index, target);
        linkedBoards = moved;
        channels = moved.Where(item => item.Available).ToArray();
        boardOffset = Reveal(boardOffset, target);
        SaveOrder(isChannels: true, moved.Select(board => board.Id));
        RenderSharing();
        int action = (direction < 0 && target > 0) || target == moved.Length - 1 ? 1 : 2;
        FocusSharing(BoardRowStart + (target - boardOffset) * BoardStride + action);
    }

    private void MoveCharacter(int slot, int direction)
    {
        int index = characterOffset + slot, target = index + direction;
        if (target < 0 || target >= sharedCharacters.Count)
            return;
        var moved = ShiftRow(sharedCharacters, index, target);
        sharedCharacters = moved;
        characterOffset = Reveal(characterOffset, target);
        SaveOrder(isChannels: false, moved.Select(character => character.Id));
        RenderSharing();
        int action = (direction < 0 && target > 0) || target == moved.Length - 1 ? 2 : 3;
        FocusSharing(CharacterRowStart + (target - characterOffset) * CharacterStride + action);
    }

    private void SaveOrder(bool isChannels, IEnumerable<string> ids)
    {
        if (!order.Save(isChannels, ids))
            SetNotice("Row order changed for this session. Windows couldn’t remember it.");
    }

    private int RevealCharacter(int row)
    {
        if (row < 0)
            return CharacterList;
        int offset = Reveal(characterOffset, row);
        if (offset != characterOffset)
        {
            characterOffset = offset;
            RenderSharing();
        }
        return CharacterRowStart + (row - characterOffset) * CharacterStride + 1;
    }

    private static int Reveal(int offset, int row) => row < offset ? row : row >= offset + RowSlots ? row - RowSlots + 1 : offset;

    private static T[] ShiftRow<T>(IReadOnlyList<T> rows, int index, int target)
    {
        var moved = rows.ToArray();
        (moved[index], moved[target]) = (moved[target], moved[index]);
        return moved;
    }

    private bool HandleSharingScroll(nuint parameter, nint source)
    {
        bool board = source != 0 && source == Native.GetDlgItem(window, BoardScroll);
        if (!board && (source == 0 || source != Native.GetDlgItem(window, CharacterScroll)))
            return false;
        int count = board ? linkedBoards.Count : sharedCharacters.Count;
        ref int offset = ref (board ? ref boardOffset : ref characterOffset);
        var info = new ScrollInfo { Size = (uint)Marshal.SizeOf<ScrollInfo>(), Mask = 0x10 }; // SIF_TRACKPOS
        int next = (parameter & 0xffff) switch
        {
            0 => offset - 1,
            1 => offset + 1,
            2 => offset - RowSlots,
            3 => offset + RowSlots,
            4 or 5 when GetScrollInfo(source, 2, ref info) != 0 => info.TrackPosition,
            6 => 0,
            7 => count,
            _ => offset,
        };
        next = Math.Clamp(next, 0, Math.Max(0, count - RowSlots));
        if (next != offset)
        {
            offset = next;
            RenderSharing();
        }
        return true;
    }

    private void ConfigureScroll(int id, int count, int offset)
    {
        var info = new ScrollInfo { Size = (uint)Marshal.SizeOf<ScrollInfo>(), Mask = 7,
            Maximum = Math.Max(0, count - 1), Page = RowSlots, Position = offset };
        _ = SetScrollInfo(Native.GetDlgItem(window, id), 2, in info, 1); // SB_CTL
        Show(id, count > RowSlots);
    }

    private string BoardLabel(LinkedChannel board)
    {
        string label = board.Available ? $"#{board.Name}" : "Unavailable board";
        return linkedBoards.Count(item => item.Name == board.Name) <= 1 ? label :
            $"{label} ({board.Id[^Math.Min(6, board.Id.Length)..]})";
    }

    private void FillCombo(int control, IEnumerable<string> labels, int selected)
    {
        Native.Send(window, control, Native.ComboReset, 0, 0);
        foreach (string label in labels)
            Native.SendText(window, control, Native.ComboAddString, 0, label);
        Native.Send(window, control, Native.ComboSetSelection, unchecked((nuint)selected), 0);
    }

    private int ComboSelection(int control) => (int)Native.Send(window, control, Native.ComboGetSelection, 0, 0);

    private bool DestinationIsDropped()
    {
        if (ComboDropped(CharacterList) || ComboDropped(ChannelCombo))
            return true;
        for (int slot = 0; slot < RowSlots; slot++)
        {
            int row = CharacterRowStart + slot * CharacterStride;
            if (ComboDropped(row) || ComboDropped(row + 1))
                return true;
        }
        return false;
    }

    private bool ComboDropped(int control) => Native.Send(window, control, 0x0157, 0, 0) != 0; // CB_GETDROPPEDSTATE

    private void FocusSharing(int control) => Native.Post(window, 0x0028, (nuint)Native.GetDlgItem(window, control), 1); // WM_NEXTDLGCTL

    private static T? ItemAt<T>(IReadOnlyList<T> rows, int index) where T : class => index >= 0 && index < rows.Count ? rows[index] : null;

    private static int IndexOf<T>(IReadOnlyList<T> rows, Predicate<T> match)
    {
        for (int index = 0; index < rows.Count; index++)
            if (match(rows[index]))
                return index;
        return -1;
    }

    private unsafe string ReadCode()
    {
        char* buffer = stackalloc char[65];
        var length = Native.GetText(window, Code, buffer, 65);
        return new string(buffer, 0, (int)length);
    }

    private static uint? LastInputStamp()
    {
        var input = new LastInput { Size = 8 };
        return GetLastInputInfo(ref input) == 0 ? null : input.Tick;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct ScrollInfo
    {
        internal uint Size, Mask;
        internal int Minimum, Maximum;
        internal uint Page;
        internal int Position, TrackPosition;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct LastInput { internal uint Size, Tick; }

    [LibraryImport("user32.dll")]
    private static partial int GetScrollInfo(nint window, int bar, ref ScrollInfo info);

    [LibraryImport("user32.dll")]
    private static partial int SetScrollInfo(nint window, int bar, in ScrollInfo info, int redraw);

    [LibraryImport("user32.dll", EntryPoint = "SendMessageW")]
    private static partial nint SetDialogDefault(nint window, uint message, nuint first, nint second);

    [LibraryImport("user32.dll")]
    private static partial int MapDialogRect(nint dialog, ref DialogRectangle rectangle);

    [LibraryImport("user32.dll")]
    private static partial int GetClientRect(nint window, out DialogRectangle rectangle);

    [LibraryImport("user32.dll")]
    private static partial int ClientToScreen(nint window, ref Native.Point point);

    [LibraryImport("user32.dll")]
    private static partial int IsIconic(nint window);

    [LibraryImport("user32.dll")]
    private static partial int GetLastInputInfo(ref LastInput input);

    [LibraryImport("uxtheme.dll")]
    private static partial int IsThemeActive();

    [LibraryImport("uxtheme.dll")]
    private static partial int IsAppThemed();
}

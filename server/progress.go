package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type partyProgress struct {
	lowest, highest       float64 // In tenths of a level, before rounding.
	partyKey, snapshotKey string
}

func measureParty(rows []rosterEntry) partyProgress {
	var party partyProgress
	var saved, players int
	var members, snapshots []string
	for _, row := range rows {
		if !row.Primary || row.excludesFromRange() {
			continue
		}
		players++
		if row.SavedAt == 0 {
			continue
		}
		level := levelTenths(row.xpSnapshot)
		if saved == 0 {
			party.lowest, party.highest = level, level
		}
		saved++
		party.lowest = min(party.lowest, level)
		party.highest = max(party.highest, level)
		member := row.User + "/" + row.CharacterID
		members = append(members, member)
		snapshots = append(snapshots, fmt.Sprintf("%s/%d", member, row.SavedAt))
	}
	if players >= 2 && saved == players {
		slices.Sort(members)
		slices.Sort(snapshots)
		// Start a fresh baseline when upgrading from whole-level milestones.
		party.partyKey = "fractional:" + strings.Join(members, ",")
		party.snapshotKey = strings.Join(snapshots, ",")
	}
	return party
}

func (b *trackerBot) reportPartyProgress(ctx context.Context, session discordTracker, channel, board string, party partyProgress) error {
	var previousKey string
	var previouslyOutside bool
	err := b.store.db.QueryRowContext(ctx, `
		SELECT party_key, catch_up FROM discord_party_progress WHERE discord_channel_id = ?`, channel).
		Scan(&previousKey, &previouslyOutside)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// Account for floating-point error at an exact two-level boundary.
	outside := party.partyKey != "" && party.highest-party.lowest > partyLevelRange+1e-9
	if err == nil && previousKey == party.partyKey && previouslyOutside == outside {
		return nil
	}
	if previousKey != "" && previousKey == party.partyKey && previouslyOutside && !outside {
		if err := session.privateChannel(ctx, channel); err != nil {
			return err
		}
		levels := chartLevel(party.lowest) + "–" + chartLevel(party.highest)
		nonce := sha256.Sum256([]byte(channel + "/" + party.snapshotKey))
		if err := session.announce(ctx, channel, board, levels, fmt.Sprintf("%x", nonce[:12])); err != nil {
			return err
		}
	}
	_, err = b.store.db.ExecContext(ctx, `
		INSERT INTO discord_party_progress (discord_channel_id, party_key, catch_up) VALUES (?, ?, ?)
		ON CONFLICT(discord_channel_id) DO UPDATE SET party_key = excluded.party_key, catch_up = excluded.catch_up`,
		channel, party.partyKey, outside)
	return err
}

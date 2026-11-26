package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	sqlite "github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
)

//go:embed schema.sql
var schema string

var (
	errUnauthorized      = errors.New("link code or device credential is invalid")
	errForbidden         = errors.New("Discord board is not linked or available")
	errConflict          = errors.New("character is already shared to another Discord board")
	errAssignmentChanged = errors.New("sharing row changed or replacement character is already shared")
	errCharacter         = errors.New("character does not belong to this account")
	errUntracked         = errors.New("character is not tracked")
)

const (
	pairingCodeLifetime   = 10 * time.Minute
	deviceLinkLifetime    = 90 * 24 * time.Hour
	legacyDeviceLinkGrace = 30 * 24 * time.Hour
)

type store struct{ db *sql.DB }

func openStore(path string) (*store, error) {
	db, err := openStoreDB(path)
	if err != nil {
		return nil, err
	}
	if err := initializeStore(db, time.Now()); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize database: %w", err)
	}
	return &store{db}, nil
}

func openStoreDB(path string) (*sql.DB, error) {
	db, err := driver.Open(path, func(conn *sqlite.Conn) error {
		if err := conn.CreateFunction("fxp_character_name_key", 1, sqlite.DETERMINISTIC, func(ctx sqlite.Context, args ...sqlite.Value) {
			ctx.ResultText(characterNameKey(args[0].Text()))
		}); err != nil {
			return err
		}
		return conn.Exec("PRAGMA foreign_keys = ON")
	})
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

const databaseSchemaVersion = 4

func initializeStore(db *sql.DB, now time.Time) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		if _, err := tx.Exec(`
			ALTER TABLE latest_character_snapshots ADD COLUMN addon_version TEXT NOT NULL DEFAULT '';
			ALTER TABLE latest_character_snapshots ADD COLUMN capture_event TEXT NOT NULL DEFAULT '';
			ALTER TABLE latest_character_snapshots ADD COLUMN client_version TEXT NOT NULL DEFAULT '';
			ALTER TABLE latest_character_snapshots ADD COLUMN server_version TEXT NOT NULL DEFAULT '';
			PRAGMA user_version = 1;
		`); err != nil {
			return err
		}
		fallthrough
	case 1:
		if _, err := tx.Exec(`
			ALTER TABLE linked_devices ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0;
			CREATE INDEX linked_devices_by_expiry ON linked_devices (expires_at);
			CREATE INDEX pairing_codes_by_expiry ON pairing_codes (expires_at);
			PRAGMA user_version = 2;
		`); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE linked_devices SET expires_at = ?", now.Add(legacyDeviceLinkGrace).Unix()); err != nil {
			return err
		}
		fallthrough
	case 2:
		if err := migrateChannelScopes(tx, now); err != nil {
			return err
		}
		fallthrough
	case 3:
		if _, err := tx.Exec(`
			ALTER TABLE characters ADD COLUMN exclude_from_level_range INTEGER NOT NULL DEFAULT 0
				CHECK (exclude_from_level_range IN (0, 1));
			PRAGMA user_version = 4;
		`); err != nil {
			return err
		}
	case databaseSchemaVersion:
	default:
		return fmt.Errorf("unsupported database schema version %d", version)
	}
	if err := purgeExpiredLinks(context.Background(), tx, now); err != nil {
		return err
	}
	return tx.Commit()
}

func purgeExpiredLinks(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM pairing_codes WHERE expires_at <= ?", now.Unix()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM linked_devices WHERE expires_at <= ?", now.Unix())
	return err
}

func (s *store) registerChannels(guild string, channels map[string]bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for channel := range channels {
		var savedGuild string
		err := tx.QueryRow("SELECT discord_guild_id FROM tracked_channels WHERE discord_channel_id = ?", channel).Scan(&savedGuild)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.Exec("INSERT INTO tracked_channels VALUES (?, ?)", channel, guild); err != nil {
				return err
			}
		case err != nil:
			return err
		case savedGuild != guild:
			return fmt.Errorf("channel %s belongs to a different configured Discord server", channel)
		}
	}
	return tx.Commit()
}

func (s *store) revokePCs(ctx context.Context, owner string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM linked_devices WHERE owner_discord_user_id = ?", owner); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM pairing_codes WHERE owner_discord_user_id = ?", owner); err != nil {
		return err
	}
	return tx.Commit()
}

type catalogEntry struct {
	Key  string `json:"game_key"`
	Name string `json:"display_name"`
}

type character struct {
	ID                    string `json:"character_id"`
	Key                   string `json:"game_key"`
	Name                  string `json:"display_name"`
	Tracking              bool   `json:"tracking"`
	Channel               string `json:"channel_id,omitempty"`
	ExcludeFromLevelRange bool   `json:"-"`
}

func (s *store) updateCatalog(ctx context.Context, owner string, entries []catalogEntry, access *channelAccess) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if access != nil {
		if err := access.check(ctx, tx, time.Now()); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		if access != nil {
			var channel string
			err := tx.QueryRowContext(ctx, `SELECT l.discord_channel_id
				FROM characters c JOIN channel_character_links l USING (owner_discord_user_id, character_id)
				WHERE c.owner_discord_user_id = ? AND c.game_character_key = ?`, owner, entry.Key).Scan(&channel)
			switch {
			case err == nil && !access.channels[channel]:
				continue
			case err != nil && !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		var id [12]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO characters (owner_discord_user_id, character_id, game_character_key, display_name)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(owner_discord_user_id, game_character_key)
			DO UPDATE SET display_name = excluded.display_name`,
			owner, hex.EncodeToString(id[:]), entry.Key, entry.Name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *store) characters(ctx context.Context, owner string) ([]character, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.character_id, c.game_character_key, c.display_name, COALESCE(l.discord_channel_id, ''),
			c.exclude_from_level_range
		FROM characters c LEFT JOIN channel_character_links l USING (owner_discord_user_id, character_id)
		WHERE c.owner_discord_user_id = ?
		ORDER BY c.display_name COLLATE NOCASE, c.character_id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []character{}
	for rows.Next() {
		var c character
		if err := rows.Scan(&c.ID, &c.Key, &c.Name, &c.Channel, &c.ExcludeFromLevelRange); err != nil {
			return nil, err
		}
		c.Tracking = c.Channel != ""
		result = append(result, c)
	}
	return result, rows.Err()
}

func (s *store) setLevelRangeExclusion(ctx context.Context, channel, owner, id string, exclude bool) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE characters SET exclude_from_level_range = ?
		WHERE owner_discord_user_id = ? AND character_id = ?
			AND EXISTS (
				SELECT 1 FROM channel_character_links
				WHERE discord_channel_id = ? AND owner_discord_user_id = ? AND character_id = ?
			)`, exclude, owner, id, channel, owner, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return errUntracked
	}
	return err
}

func (s *store) selectCharacters(ctx context.Context, channel, owner string, ids []string, primary string) error {
	return s.writeSelection(ctx, channel, owner, ids, primary, nil)
}

func (s *store) writeSelection(ctx context.Context, channel, owner string, ids []string, primary string, access *channelAccess) error {
	if primary != "" && !slices.Contains(ids, primary) {
		return errors.New("the primary character must be selected")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if access != nil {
		if err := access.check(ctx, tx, time.Now()); err != nil {
			return err
		}
		if !access.channels[channel] {
			return errForbidden
		}
	}
	for _, id := range ids {
		current, err := assignedChannel(ctx, tx, owner, id)
		if err != nil {
			return err
		}
		if current != "" && current != channel {
			return errConflict
		}
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM channel_character_links WHERE discord_channel_id = ? AND owner_discord_user_id = ?`, channel, owner); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "INSERT INTO channel_character_links VALUES (?, ?, ?, ?)",
			channel, owner, id, id == primary); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type channelAccess struct {
	device   deviceSession
	channels map[string]bool
}

func (access *channelAccess) check(ctx context.Context, tx *sql.Tx, now time.Time) error {
	if err := checkDevice(ctx, tx, access.device, now); err != nil {
		return err
	}
	if len(access.channels) == 0 {
		return nil
	}
	current, err := deviceChannels(ctx, tx, access.device)
	if err != nil {
		return err
	}
	// Unlinking can remove a scope after the request checks Discord.
	for id := range access.channels {
		if !current[id] {
			delete(access.channels, id)
		}
	}
	return nil
}

func assignedChannel(ctx context.Context, tx *sql.Tx, owner, id string) (string, error) {
	var channel string
	err := tx.QueryRowContext(ctx, `SELECT discord_channel_id FROM channel_character_links
		WHERE owner_discord_user_id = ? AND character_id = ?`, owner, id).Scan(&channel)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return channel, err
}

type characterReplacement struct {
	id, expectedChannel string
}

func ownedCharacterChannel(ctx context.Context, tx *sql.Tx, owner, id string) (string, error) {
	var channel string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(l.discord_channel_id, '')
		FROM characters c LEFT JOIN channel_character_links l USING (owner_discord_user_id, character_id)
		WHERE c.owner_discord_user_id = ? AND c.character_id = ?`, owner, id).Scan(&channel)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errCharacter
	}
	return channel, err
}

func (s *store) assignChannel(ctx context.Context, access channelAccess, id, channel string, replacement *characterReplacement) error {
	owner := access.device.owner
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := access.check(ctx, tx, time.Now()); err != nil {
		return err
	}
	if (channel != "" && !access.channels[channel]) || (replacement != nil && !access.channels[replacement.expectedChannel]) {
		return errForbidden
	}
	previous, err := ownedCharacterChannel(ctx, tx, owner, id)
	if err != nil {
		return err
	}
	if previous != "" && !access.channels[previous] {
		return errConflict
	}
	if replacement == nil && previous == channel {
		return nil
	}
	if replacement != nil {
		newChannel, err := ownedCharacterChannel(ctx, tx, owner, replacement.id)
		if err != nil {
			return err
		}
		if previous == "" && newChannel == channel {
			return nil // The requested replacement is already in effect.
		}
		if previous != replacement.expectedChannel || newChannel != "" {
			return errAssignmentChanged
		}
		if previous == channel {
			// Keep the outgoing character's primary position when keeping the board.
			if _, err := tx.ExecContext(ctx, `UPDATE channel_character_links SET character_id = ?
				WHERE owner_discord_user_id = ? AND character_id = ?`, replacement.id, owner, id); err != nil {
				return err
			}
			return tx.Commit()
		}
	}
	if previous != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM channel_character_links
			WHERE owner_discord_user_id = ? AND character_id = ?`, owner, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE channel_character_links SET is_primary = 1
			WHERE rowid = (SELECT rowid FROM channel_character_links
				WHERE owner_discord_user_id = ? AND discord_channel_id = ?
				ORDER BY is_primary DESC, character_id LIMIT 1)`, owner, previous); err != nil {
			return err
		}
	}
	if channel != "" {
		if replacement != nil {
			id = replacement.id
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_character_links VALUES (?, ?, ?, NOT EXISTS(
			SELECT 1 FROM channel_character_links WHERE owner_discord_user_id = ? AND discord_channel_id = ? AND is_primary = 1))`,
			channel, owner, id, owner, channel); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *store) primaryCharacters(ctx context.Context, owner string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT discord_channel_id, character_id FROM channel_character_links
		WHERE owner_discord_user_id = ? AND is_primary = 1`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	selection := make(map[string]string)
	for rows.Next() {
		var channel, character string
		if err := rows.Scan(&channel, &character); err != nil {
			return nil, err
		}
		selection[channel] = character
	}
	return selection, rows.Err()
}

type xpSnapshot struct {
	SavedAt       int64  `json:"saved_at"`
	Level         int    `json:"level"`
	XP            int    `json:"xp"`
	MaxXP         int    `json:"max_xp"`
	AddonVersion  string `json:"addon_version"`
	CaptureEvent  string `json:"capture_event"`
	ClientVersion string `json:"client_version"`
}

func (s *store) saveXP(ctx context.Context, owner, id string, snapshot xpSnapshot, now time.Time, access *channelAccess) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if access != nil {
		if err := access.check(ctx, tx, now); err != nil {
			return false, err
		}
	}
	channel, err := assignedChannel(ctx, tx, owner, id)
	if err != nil {
		return false, err
	}
	if channel == "" || (access != nil && !access.channels[channel]) {
		return false, errUntracked
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO latest_character_snapshots (
			owner_discord_user_id, character_id, saved_at, received_at, level, xp, max_xp,
			addon_version, capture_event, client_version, server_version
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(owner_discord_user_id, character_id) DO UPDATE SET
			saved_at = excluded.saved_at, received_at = excluded.received_at,
			level = excluded.level, xp = excluded.xp, max_xp = excluded.max_xp,
			addon_version = excluded.addon_version, capture_event = excluded.capture_event,
			client_version = excluded.client_version, server_version = excluded.server_version
		WHERE excluded.saved_at > latest_character_snapshots.saved_at`,
		owner, id, snapshot.SavedAt, now.Unix(), snapshot.Level, snapshot.XP, snapshot.MaxXP,
		snapshot.AddonVersion, snapshot.CaptureEvent, snapshot.ClientVersion, serverVersion)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return changed != 0, tx.Commit()
}

type rosterEntry struct {
	User, CharacterID, Name        string
	Primary, ExcludeFromLevelRange bool
	IgnoreLevelGap                 bool
	xpSnapshot
}

func (row rosterEntry) excludesFromRange() bool {
	return row.ExcludeFromLevelRange || row.IgnoreLevelGap
}

func (s *store) roster(ctx context.Context, channel string) ([]rosterEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT l.owner_discord_user_id, l.character_id, c.display_name, l.is_primary, c.exclude_from_level_range,
			EXISTS (
				SELECT 1 FROM discord_level_ignores
				WHERE discord_channel_id = l.discord_channel_id AND kind = 'character'
					AND rule_key = fxp_character_name_key(c.display_name)
			) OR EXISTS (
				SELECT 1 FROM discord_level_ignores
				WHERE discord_channel_id = l.discord_channel_id AND kind = 'player' AND rule_key = l.owner_discord_user_id
			),
			coalesce(x.saved_at, 0), coalesce(x.level, 0), coalesce(x.xp, 0), coalesce(x.max_xp, 0)
		FROM channel_character_links l
		JOIN characters c USING (owner_discord_user_id, character_id)
		LEFT JOIN latest_character_snapshots x USING (owner_discord_user_id, character_id)
		WHERE l.discord_channel_id = ?
		ORDER BY l.owner_discord_user_id, l.is_primary DESC, c.display_name COLLATE NOCASE`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []rosterEntry
	for rows.Next() {
		var row rosterEntry
		if err := rows.Scan(&row.User, &row.CharacterID, &row.Name, &row.Primary, &row.ExcludeFromLevelRange, &row.IgnoreLevelGap,
			&row.SavedAt, &row.Level, &row.XP, &row.MaxXP); err != nil {
			return nil, err
		}
		entries = append(entries, row)
	}
	return entries, rows.Err()
}

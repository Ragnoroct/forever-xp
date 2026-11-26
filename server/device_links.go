package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"strings"
	"time"
)

func migrateChannelScopes(tx *sql.Tx, now time.Time) error {
	if _, err := tx.Exec(`
		CREATE TABLE device_channel_links (
			token_hash BLOB NOT NULL REFERENCES linked_devices (token_hash) ON DELETE CASCADE,
			discord_channel_id TEXT NOT NULL REFERENCES tracked_channels (discord_channel_id) ON DELETE CASCADE,
			PRIMARY KEY (token_hash, discord_channel_id)
		);`); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		INSERT INTO device_channel_links
		SELECT DISTINCT d.token_hash, l.discord_channel_id
		FROM linked_devices d JOIN channel_character_links l USING (owner_discord_user_id)
		WHERE d.expires_at > ?`, now.Unix()); err != nil {
		return err
	}

	_, err := tx.Exec(`
		DELETE FROM channel_character_links WHERE rowid IN (
			SELECT id FROM (
				SELECT rowid AS id, ROW_NUMBER() OVER (
					PARTITION BY owner_discord_user_id, character_id
					ORDER BY is_primary DESC, LENGTH(discord_channel_id), discord_channel_id
				) AS preference FROM channel_character_links
			) WHERE preference > 1
		);
		DROP INDEX channel_character_links_by_character;
		CREATE UNIQUE INDEX channel_character_links_by_character
			ON channel_character_links (owner_discord_user_id, character_id);

		DROP TABLE pairing_codes;
		CREATE TABLE pairing_codes (
			owner_discord_user_id TEXT NOT NULL,
			discord_channel_id TEXT NOT NULL REFERENCES tracked_channels (discord_channel_id) ON DELETE CASCADE,
			discord_username TEXT NOT NULL,
			code_hash BLOB NOT NULL UNIQUE,
			expires_at INTEGER NOT NULL,
			PRIMARY KEY (owner_discord_user_id, discord_channel_id)
		);
		CREATE INDEX pairing_codes_by_expiry ON pairing_codes (expires_at);
		PRAGMA user_version = 3;
	`)
	return err
}

type pairingGrant struct {
	user, username, channel string
	hash                    [32]byte
}

type deviceSession struct {
	owner string
	hash  [32]byte
}

func (s *store) issueCode(ctx context.Context, channel, user, username string, now time.Time) (string, error) {
	var key [10]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", err
	}
	code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(key[:])
	hash := sha256.Sum256([]byte(code))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := purgeExpiredLinks(ctx, tx, now); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO pairing_codes VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(owner_discord_user_id, discord_channel_id) DO UPDATE SET
			discord_username = excluded.discord_username, code_hash = excluded.code_hash, expires_at = excluded.expires_at`,
		user, channel, username, hash[:], now.Add(pairingCodeLifetime).Unix())
	if err != nil {
		return "", err
	}
	return code, tx.Commit()
}

func (s *store) pairingGrant(ctx context.Context, code string, now time.Time) (pairingGrant, error) {
	code = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	grant := pairingGrant{hash: sha256.Sum256([]byte(code))}
	err := s.db.QueryRowContext(ctx, `
		SELECT owner_discord_user_id, discord_username, discord_channel_id
		FROM pairing_codes WHERE code_hash = ? AND expires_at > ?`, grant.hash[:], now.Unix()).
		Scan(&grant.user, &grant.username, &grant.channel)
	if errors.Is(err, sql.ErrNoRows) {
		return pairingGrant{}, errUnauthorized
	}
	return grant, err
}

func (s *store) redeemCode(ctx context.Context, grant pairingGrant, token string, now time.Time) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var tokenHash [32]byte
	if token != "" {
		tokenHash = sha256.Sum256([]byte(token))
		if err := checkDevice(ctx, tx, deviceSession{owner: grant.user, hash: tokenHash}, now); err != nil {
			return "", err
		}
	} else {
		var key [32]byte
		if _, err := rand.Read(key[:]); err != nil {
			return "", err
		}
		token = base64.RawURLEncoding.EncodeToString(key[:])
		tokenHash = sha256.Sum256([]byte(token))
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO linked_devices (token_hash, owner_discord_user_id, expires_at) VALUES (?, ?, ?)`,
			tokenHash[:], grant.user, now.Add(deviceLinkLifetime).Unix()); err != nil {
			return "", err
		}
	}
	used, err := tx.ExecContext(ctx, `DELETE FROM pairing_codes
		WHERE code_hash = ? AND owner_discord_user_id = ? AND discord_channel_id = ? AND expires_at > ?`,
		grant.hash[:], grant.user, grant.channel, now.Unix())
	if err != nil {
		return "", err
	}
	count, err := used.RowsAffected()
	if err != nil {
		return "", err
	}
	if count != 1 {
		return "", errUnauthorized
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO device_channel_links VALUES (?, ?) ON CONFLICT DO NOTHING`,
		tokenHash[:], grant.channel); err != nil {
		return "", err
	}
	return token, tx.Commit()
}

const credentialQuery = `SELECT owner_discord_user_id FROM linked_devices WHERE token_hash = ? AND expires_at > ?`

func (s *store) credential(ctx context.Context, token string, now time.Time) (deviceSession, error) {
	device := deviceSession{hash: sha256.Sum256([]byte(token))}
	err := s.db.QueryRowContext(ctx, credentialQuery, device.hash[:], now.Unix()).Scan(&device.owner)
	return device, err
}

func (s *store) credentialOwner(ctx context.Context, token string, now time.Time) (string, error) {
	device, err := s.credential(ctx, token, now)
	return device.owner, err
}

func checkDevice(ctx context.Context, tx *sql.Tx, device deviceSession, now time.Time) error {
	var owner string
	err := tx.QueryRowContext(ctx, credentialQuery, device.hash[:], now.Unix()).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return errUnauthorized
	}
	if err == nil && owner != device.owner {
		return errForbidden
	}
	return err
}

func (s *store) unlinkChannel(ctx context.Context, device deviceSession, channel string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkDevice(ctx, tx, device, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM device_channel_links WHERE token_hash = ? AND discord_channel_id = ?`,
		device.hash[:], channel); err != nil {
		return err
	}
	return tx.Commit()
}

type deviceChannelQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func deviceChannels(ctx context.Context, db deviceChannelQuery, device deviceSession) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT discord_channel_id FROM device_channel_links WHERE token_hash = ?`, device.hash[:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	channels := make(map[string]bool)
	for rows.Next() {
		var channel string
		if err := rows.Scan(&channel); err != nil {
			return nil, err
		}
		channels[channel] = true
	}
	return channels, rows.Err()
}

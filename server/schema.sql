PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS tracked_channels (
    discord_channel_id TEXT PRIMARY KEY NOT NULL,
    discord_guild_id TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS characters (
    owner_discord_user_id TEXT NOT NULL,
    character_id TEXT NOT NULL,
    game_character_key TEXT NOT NULL,
    display_name TEXT NOT NULL,
    PRIMARY KEY (owner_discord_user_id, character_id),
    UNIQUE (owner_discord_user_id, game_character_key)
);

CREATE TABLE IF NOT EXISTS channel_character_links (
    discord_channel_id TEXT NOT NULL REFERENCES tracked_channels (discord_channel_id) ON DELETE CASCADE,
    owner_discord_user_id TEXT NOT NULL,
    character_id TEXT NOT NULL,
    is_primary INTEGER NOT NULL DEFAULT 0 CHECK (is_primary IN (0, 1)),
    PRIMARY KEY (discord_channel_id, owner_discord_user_id, character_id),
    FOREIGN KEY (owner_discord_user_id, character_id)
        REFERENCES characters (owner_discord_user_id, character_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS channel_character_links_by_character
    ON channel_character_links (owner_discord_user_id, character_id);

CREATE UNIQUE INDEX IF NOT EXISTS channel_character_links_one_primary
    ON channel_character_links (discord_channel_id, owner_discord_user_id)
    WHERE is_primary = 1;

CREATE TABLE IF NOT EXISTS latest_character_snapshots (
    owner_discord_user_id TEXT NOT NULL,
    character_id TEXT NOT NULL,
    saved_at INTEGER NOT NULL CHECK (saved_at > 0),
    received_at INTEGER NOT NULL CHECK (received_at > 0),
    level INTEGER NOT NULL CHECK (level > 0),
    xp INTEGER NOT NULL CHECK (xp >= 0),
    max_xp INTEGER NOT NULL CHECK (max_xp >= 0 AND (max_xp = 0 OR xp <= max_xp)),
    PRIMARY KEY (owner_discord_user_id, character_id),
    FOREIGN KEY (owner_discord_user_id, character_id)
        REFERENCES characters (owner_discord_user_id, character_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS discord_boards (
    discord_channel_id TEXT PRIMARY KEY NOT NULL REFERENCES tracked_channels (discord_channel_id) ON DELETE CASCADE,
    discord_message_id TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS discord_party_progress (
    discord_channel_id TEXT PRIMARY KEY NOT NULL REFERENCES discord_boards (discord_channel_id) ON DELETE CASCADE,
    party_key TEXT NOT NULL,
    catch_up INTEGER NOT NULL CHECK (catch_up IN (0, 1))
);

CREATE TABLE IF NOT EXISTS discord_level_ignores (
    discord_channel_id TEXT NOT NULL REFERENCES tracked_channels (discord_channel_id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('character', 'player')),
    rule_key TEXT NOT NULL,
    value TEXT NOT NULL,
    PRIMARY KEY (discord_channel_id, kind, rule_key)
);

CREATE TABLE IF NOT EXISTS pairing_codes (
    owner_discord_user_id TEXT PRIMARY KEY NOT NULL,
    discord_username TEXT NOT NULL,
    code_hash BLOB NOT NULL UNIQUE,
    expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS linked_devices (
    token_hash BLOB PRIMARY KEY NOT NULL,
    owner_discord_user_id TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS linked_devices_by_owner ON linked_devices (owner_discord_user_id);

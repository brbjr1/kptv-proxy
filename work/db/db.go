// work/db/db.go
package db

import (
	"database/sql"
	"kptv-proxy/work/constants"
	"kptv-proxy/work/logger"
	"sync"

	_ "github.com/ncruces/go-sqlite3/driver"
)

var (
	instance *sql.DB
	once     sync.Once
)

// Get returns the singleton database connection, initializing it on first call.
// The database file is created at /settings/kptv.db if it does not exist.
// Foreign key enforcement is enabled at the connection level.
func Get() *sql.DB {
	once.Do(func() {
		var err error
		instance, err = sql.Open("sqlite3", constants.Internal.DatabasePath)
		if err != nil {
			logger.Error("{db - Get} Failed to open database: %v", err)
			panic(err)
		}

		// SQLite performs best with a single writer; cap the pool accordingly.
		instance.SetMaxOpenConns(1)

		if err = initSchema(instance); err != nil {
			logger.Error("{db - Get} Failed to initialize schema: %v", err)
			panic(err)
		}

	})
	return instance
}

// Close shuts down the database connection. Should be called during application
// shutdown after all other components have stopped accessing the database.
func Close() {
	if instance != nil {
		if err := instance.Close(); err != nil {
			logger.Error("{db - Close} Error closing database: %v", err)
		}
	}
}

// initSchema applies PRAGMA settings and creates all tables and indexes
// if they do not already exist. Safe to call on every startup.
func initSchema(db *sql.DB) error {
	_, err := db.Exec(`PRAGMA foreign_keys = ON;`)
	if err != nil {
		return err
	}

	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS kp_settings (
		id        INTEGER PRIMARY KEY AUTOINCREMENT,
		the_key   TEXT    NOT NULL UNIQUE,
		the_value TEXT    NOT NULL
	);

	CREATE TABLE IF NOT EXISTS kp_sources (
		id               INTEGER PRIMARY KEY AUTOINCREMENT,
		name             TEXT    NOT NULL,
		uri              TEXT    NOT NULL,
		uname            TEXT    NOT NULL DEFAULT '',
		pword            TEXT    NOT NULL DEFAULT '',
		sort_order       INTEGER NOT NULL DEFAULT 1,
		max_cnx          INTEGER NOT NULL DEFAULT 5,
		max_stream_to    TEXT    NOT NULL DEFAULT '30s',
		retry_delay      TEXT    NOT NULL DEFAULT '5s',
		max_retries      INTEGER NOT NULL DEFAULT 3,
		max_failures     INTEGER NOT NULL DEFAULT 5,
		min_data_size    INTEGER NOT NULL DEFAULT 2,
		user_agent       TEXT    NOT NULL DEFAULT '',
		req_origin       TEXT    NOT NULL DEFAULT '',
		req_referer      TEXT    NOT NULL DEFAULT '',
		live_inc_regex   TEXT    NOT NULL DEFAULT '',
		live_exc_regex   TEXT    NOT NULL DEFAULT '',
		series_inc_regex TEXT    NOT NULL DEFAULT '',
		series_exc_regex TEXT    NOT NULL DEFAULT '',
		vod_inc_regex    TEXT    NOT NULL DEFAULT '',
		vod_exc_regex    TEXT    NOT NULL DEFAULT '',
		transcode_enabled INTEGER NOT NULL DEFAULT 0,
		transcode_resolution TEXT NOT NULL DEFAULT '',
		use_source_channel_number INTEGER NOT NULL DEFAULT 0,
		starting_channel_number INTEGER NOT NULL DEFAULT 0,
		epg_sources      TEXT    NOT NULL DEFAULT '[]',
		group_map        TEXT    NOT NULL DEFAULT '{}'
	);

	CREATE TABLE IF NOT EXISTS kp_epgs (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		name       TEXT    NOT NULL,
		url        TEXT    NOT NULL,
		sort_order INTEGER NOT NULL DEFAULT 1
	);

	CREATE TABLE IF NOT EXISTS kp_xc_accounts (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		name          TEXT    NOT NULL,
		uname         TEXT    NOT NULL,
		pword         TEXT    NOT NULL,
		base_url_override TEXT NOT NULL DEFAULT '',
		m3u_sort_field TEXT NOT NULL DEFAULT '',
		m3u_sort_direction TEXT NOT NULL DEFAULT '',
		max_cnx       INTEGER NOT NULL DEFAULT 10,
		enable_live   INTEGER NOT NULL DEFAULT 1,
		enable_series INTEGER NOT NULL DEFAULT 0,
		enable_vod    INTEGER NOT NULL DEFAULT 0,
		allowed_sources TEXT NOT NULL DEFAULT '[]'
	);

	CREATE TABLE IF NOT EXISTS kp_sd_accounts (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		name          TEXT    NOT NULL,
		uname         TEXT    NOT NULL,
		pword         TEXT    NOT NULL,
		enabled       INTEGER NOT NULL DEFAULT 1,
		days_to_fetch INTEGER NOT NULL DEFAULT 7
	);

	CREATE TABLE IF NOT EXISTS kp_sd_lineups (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		sd_account_id INTEGER NOT NULL REFERENCES kp_sd_accounts(id) ON DELETE CASCADE,
		lineup_id     TEXT    NOT NULL DEFAULT ''
	);

	CREATE TABLE IF NOT EXISTS kp_stream_overrides (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		channel     TEXT    NOT NULL,
		s_hash      TEXT    NOT NULL,
		s_status    INTEGER NOT NULL DEFAULT 0,
		s_order     INTEGER NOT NULL DEFAULT -1,
		dead_reason TEXT    NOT NULL DEFAULT '',
		UNIQUE(channel, s_hash)
	);

	CREATE TABLE IF NOT EXISTS kp_users (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		name          TEXT    NOT NULL,
		email         TEXT    NOT NULL UNIQUE,
		username      TEXT    NOT NULL UNIQUE,
		password_hash TEXT    NOT NULL,
		created_at    INTEGER NOT NULL,
		last_login    INTEGER NOT NULL DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS kp_api_tokens (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		name        TEXT    NOT NULL,
		token_hash  TEXT    NOT NULL UNIQUE,
		permissions INTEGER NOT NULL DEFAULT 0
	);

	CREATE INDEX IF NOT EXISTS idx_sd_lineups_account     ON kp_sd_lineups(sd_account_id);
	CREATE INDEX IF NOT EXISTS idx_overrides_channel_hash ON kp_stream_overrides(channel, s_hash);	
	CREATE INDEX IF NOT EXISTS idx_users_username ON kp_users(username);
	CREATE INDEX IF NOT EXISTS idx_users_email    ON kp_users(email);
	CREATE INDEX IF NOT EXISTS idx_tokens_hash    ON kp_api_tokens(token_hash);
	`)

	if err != nil {
		return err
	}

	// Backward-compatible schema upgrades for existing installations.
	_ = ensureColumn(db, "kp_sources", "transcode_enabled", "ALTER TABLE kp_sources ADD COLUMN transcode_enabled INTEGER NOT NULL DEFAULT 0")
	_ = ensureColumn(db, "kp_sources", "transcode_resolution", "ALTER TABLE kp_sources ADD COLUMN transcode_resolution TEXT NOT NULL DEFAULT ''")
	_ = ensureColumn(db, "kp_sources", "use_source_channel_number", "ALTER TABLE kp_sources ADD COLUMN use_source_channel_number INTEGER NOT NULL DEFAULT 0")
	_ = ensureColumn(db, "kp_sources", "starting_channel_number", "ALTER TABLE kp_sources ADD COLUMN starting_channel_number INTEGER NOT NULL DEFAULT 0")
	_ = ensureColumn(db, "kp_sources", "epg_sources", "ALTER TABLE kp_sources ADD COLUMN epg_sources TEXT NOT NULL DEFAULT '[]'")
	_ = ensureColumn(db, "kp_sources", "group_map", "ALTER TABLE kp_sources ADD COLUMN group_map TEXT NOT NULL DEFAULT '{}'")
	_ = ensureColumn(db, "kp_xc_accounts", "base_url_override", "ALTER TABLE kp_xc_accounts ADD COLUMN base_url_override TEXT NOT NULL DEFAULT ''")
	_ = ensureColumn(db, "kp_xc_accounts", "m3u_sort_field", "ALTER TABLE kp_xc_accounts ADD COLUMN m3u_sort_field TEXT NOT NULL DEFAULT ''")
	_ = ensureColumn(db, "kp_xc_accounts", "m3u_sort_direction", "ALTER TABLE kp_xc_accounts ADD COLUMN m3u_sort_direction TEXT NOT NULL DEFAULT ''")
	_ = ensureColumn(db, "kp_xc_accounts", "allowed_sources", "ALTER TABLE kp_xc_accounts ADD COLUMN allowed_sources TEXT NOT NULL DEFAULT '[]'")

	return nil
}

func ensureColumn(db *sql.DB, tableName, columnName, alterSQL string) error {
	rows, err := db.Query(`PRAGMA table_info(` + tableName + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()

	var (
		cid       int
		name      string
		ctype     string
		notnull   int
		dfltValue sql.NullString
		pk        int
	)
	for rows.Next() {
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dfltValue, &pk); err != nil {
			return err
		}
		if name == columnName {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	_, err = db.Exec(alterSQL)
	return err
}

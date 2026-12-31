package db

import (
	"database/sql"
	"fmt"
	"strings"

	_ "modernc.org/sqlite"
)

const LocalSchemaSQL = `
CREATE TABLE IF NOT EXISTS scripts (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    detail_url         TEXT UNIQUE NOT NULL,
    script_url         TEXT NOT NULL DEFAULT '',
    title              TEXT NOT NULL,
    draft_info         TEXT NOT NULL DEFAULT '',
    script_date        TEXT NOT NULL DEFAULT '',
    movie_release_date TEXT NOT NULL DEFAULT '',
    imsdb_rating       REAL,
    user_rating        REAL,
    status             TEXT NOT NULL DEFAULT 'pending',
    error_message      TEXT NOT NULL DEFAULT '',
    word_count         INTEGER NOT NULL DEFAULT 0,
    char_count         INTEGER NOT NULL DEFAULT 0,
    content_sha256     TEXT NOT NULL DEFAULT '',
    crawled_at         TEXT NOT NULL DEFAULT '',
    imdb_id            TEXT NOT NULL DEFAULT '',
    tmdb_id            INTEGER,
    wikidata_qid       TEXT NOT NULL DEFAULT '',
    release_year       INTEGER,
    runtime_minutes    INTEGER,
    mpaa_rating        TEXT NOT NULL DEFAULT '',
    poster_url         TEXT NOT NULL DEFAULT '',
    directors          TEXT NOT NULL DEFAULT '',
    writers            TEXT NOT NULL DEFAULT '',
    actors             TEXT NOT NULL DEFAULT '',
    producers          TEXT NOT NULL DEFAULT '',
    studios            TEXT NOT NULL DEFAULT '',
    distributors       TEXT NOT NULL DEFAULT '',
    publishers         TEXT NOT NULL DEFAULT '',
    genres             TEXT NOT NULL DEFAULT '',
    enriched_at        TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_scripts_status       ON scripts(status);
CREATE INDEX IF NOT EXISTS idx_scripts_title        ON scripts(title COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_scripts_release_year ON scripts(release_year);
CREATE INDEX IF NOT EXISTS idx_scripts_imdb_id      ON scripts(imdb_id);

-- Local-only raw screenplay storage (uploaded to Cloudflare R2 as scripts/{id}.txt)
CREATE TABLE IF NOT EXISTS script_raw (
    script_id   INTEGER PRIMARY KEY REFERENCES scripts(id) ON DELETE CASCADE,
    script_text TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS people (
    id   INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT UNIQUE NOT NULL COLLATE NOCASE
);

CREATE TABLE IF NOT EXISTS movie_credits (
    script_id      INTEGER NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    person_id      INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    role           TEXT NOT NULL,
    character_name TEXT NOT NULL DEFAULT '',
    billing_order  INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (script_id, person_id, role)
);

CREATE INDEX IF NOT EXISTS idx_credits_role_person ON movie_credits(role, person_id, script_id);
CREATE INDEX IF NOT EXISTS idx_credits_person      ON movie_credits(person_id, script_id);
CREATE INDEX IF NOT EXISTS idx_credits_script      ON movie_credits(script_id, role);

CREATE TABLE IF NOT EXISTS companies (
    id   INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT UNIQUE NOT NULL COLLATE NOCASE
);

CREATE TABLE IF NOT EXISTS movie_companies (
    script_id  INTEGER NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    company_id INTEGER NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
    role       TEXT NOT NULL,
    PRIMARY KEY (script_id, company_id, role)
);

CREATE INDEX IF NOT EXISTS idx_companies_role_co ON movie_companies(role, company_id, script_id);
CREATE INDEX IF NOT EXISTS idx_companies_co      ON movie_companies(company_id, script_id);
CREATE INDEX IF NOT EXISTS idx_companies_script  ON movie_companies(script_id, role);

CREATE TABLE IF NOT EXISTS genres (
    id   INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT UNIQUE NOT NULL COLLATE NOCASE
);

CREATE TABLE IF NOT EXISTS movie_genres (
    script_id INTEGER NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    genre_id  INTEGER NOT NULL REFERENCES genres(id) ON DELETE CASCADE,
    PRIMARY KEY (script_id, genre_id)
);

CREATE INDEX IF NOT EXISTS idx_genres_lookup ON movie_genres(genre_id, script_id);

CREATE TABLE IF NOT EXISTS script_blocks (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    script_id      INTEGER NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    block_index    INTEGER NOT NULL,
    line_start     INTEGER NOT NULL,
    line_end       INTEGER NOT NULL,
    scene_heading  TEXT NOT NULL DEFAULT '',
    block_type     TEXT NOT NULL DEFAULT 'action',
    character_name TEXT NOT NULL DEFAULT '',
    text           TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_blocks_script ON script_blocks(script_id, block_index);
CREATE INDEX IF NOT EXISTS idx_blocks_type   ON script_blocks(block_type, script_id);
CREATE INDEX IF NOT EXISTS idx_blocks_char   ON script_blocks(character_name COLLATE NOCASE, script_id);

CREATE VIRTUAL TABLE IF NOT EXISTS blocks_fts USING fts5(
    scene_heading,
    character_name,
    text,
    content='script_blocks',
    content_rowid='id',
    tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS script_blocks_ai AFTER INSERT ON script_blocks
BEGIN
    INSERT INTO blocks_fts(rowid, scene_heading, character_name, text)
    VALUES (NEW.id, NEW.scene_heading, NEW.character_name, NEW.text);
END;

CREATE TRIGGER IF NOT EXISTS script_blocks_ad AFTER DELETE ON script_blocks
BEGIN
    INSERT INTO blocks_fts(blocks_fts, rowid, scene_heading, character_name, text)
    VALUES ('delete', OLD.id, OLD.scene_heading, OLD.character_name, OLD.text);
END;

CREATE TRIGGER IF NOT EXISTS script_blocks_au AFTER UPDATE ON script_blocks
BEGIN
    INSERT INTO blocks_fts(blocks_fts, rowid, scene_heading, character_name, text)
    VALUES ('delete', OLD.id, OLD.scene_heading, OLD.character_name, OLD.text);
    INSERT INTO blocks_fts(rowid, scene_heading, character_name, text)
    VALUES (NEW.id, NEW.scene_heading, NEW.character_name, NEW.text);
END;
`

type Credit struct {
	Name          string
	Role          string // director, writer, producer, actor
	CharacterName string
	BillingOrder  int
}

type Company struct {
	Name string
	Role string // studio, distributor, publisher
}

type Block struct {
	LineStart     int
	LineEnd       int
	SceneHeading  string
	BlockType     string // dialogue, action
	CharacterName string
	Text          string
}

func Open(path string) (*sql.DB, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(30000)&_pragma=cache_size(-65536)", path)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(LocalSchemaSQL); err != nil {
		conn.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	return conn, nil
}

func UpsertGenres(tx *sql.Tx, scriptID int64, genres []string) error {
	if _, err := tx.Exec(`DELETE FROM movie_genres WHERE script_id = ?`, scriptID); err != nil {
		return err
	}
	seen := map[string]struct{}{}
	for _, raw := range genres {
		g := strings.TrimSpace(raw)
		if g == "" {
			continue
		}
		key := strings.ToLower(g)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO genres(name) VALUES (?)`, g); err != nil {
			return err
		}
		var gid int64
		if err := tx.QueryRow(`SELECT id FROM genres WHERE name = ? COLLATE NOCASE`, g).Scan(&gid); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO movie_genres(script_id, genre_id) VALUES (?, ?)`, scriptID, gid); err != nil {
			return err
		}
	}
	return nil
}

func UpsertCredits(tx *sql.Tx, scriptID int64, credits []Credit) error {
	roles := map[string]struct{}{}
	for _, c := range credits {
		roles[c.Role] = struct{}{}
	}
	for role := range roles {
		if _, err := tx.Exec(`DELETE FROM movie_credits WHERE script_id = ? AND role = ?`, scriptID, role); err != nil {
			return err
		}
	}
	for _, c := range credits {
		name := strings.TrimSpace(c.Name)
		if name == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO people(name) VALUES (?)`, name); err != nil {
			return err
		}
		var pid int64
		if err := tx.QueryRow(`SELECT id FROM people WHERE name = ? COLLATE NOCASE`, name).Scan(&pid); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT OR REPLACE INTO movie_credits(script_id, person_id, role, character_name, billing_order) VALUES (?, ?, ?, ?, ?)`,
			scriptID, pid, c.Role, strings.TrimSpace(c.CharacterName), c.BillingOrder,
		); err != nil {
			return err
		}
	}
	return nil
}

func UpsertCompanies(tx *sql.Tx, scriptID int64, companies []Company) error {
	roles := map[string]struct{}{}
	for _, c := range companies {
		roles[c.Role] = struct{}{}
	}
	for role := range roles {
		if _, err := tx.Exec(`DELETE FROM movie_companies WHERE script_id = ? AND role = ?`, scriptID, role); err != nil {
			return err
		}
	}
	for _, c := range companies {
		name := strings.TrimSpace(c.Name)
		if name == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO companies(name) VALUES (?)`, name); err != nil {
			return err
		}
		var cid int64
		if err := tx.QueryRow(`SELECT id FROM companies WHERE name = ? COLLATE NOCASE`, name).Scan(&cid); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO movie_companies(script_id, company_id, role) VALUES (?, ?, ?)`,
			scriptID, cid, c.Role,
		); err != nil {
			return err
		}
	}
	return nil
}

func ReplaceBlocks(tx *sql.Tx, scriptID int64, blocks []Block) error {
	if _, err := tx.Exec(`DELETE FROM script_blocks WHERE script_id = ?`, scriptID); err != nil {
		return err
	}
	if len(blocks) == 0 {
		return nil
	}
	stmt, err := tx.Prepare(`
		INSERT INTO script_blocks(script_id, block_index, line_start, line_end, scene_heading, block_type, character_name, text)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for idx, b := range blocks {
		if _, err := stmt.Exec(scriptID, idx, b.LineStart, b.LineEnd, b.SceneHeading, b.BlockType, b.CharacterName, b.Text); err != nil {
			return err
		}
	}
	return nil
}

func OptimizeFTS(conn *sql.DB) error {
	_, err := conn.Exec(`INSERT INTO blocks_fts(blocks_fts) VALUES('optimize')`)
	return err
}

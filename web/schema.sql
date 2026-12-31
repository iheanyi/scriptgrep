-- Cloudflare D1 / SQLite FTS5 Schema for ScriptGrep (IMSDb Compound Search)
-- Designed to stay compact (~400 MB for all ~1,295 scripts) by storing structured
-- dialogue/action blocks in D1 and streaming full raw .txt screenplays from R2.

CREATE TABLE IF NOT EXISTS scripts (
    id                 INTEGER PRIMARY KEY,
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
    -- Enriched metadata (Wikidata / TMDB)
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

-- Normalized facet tables for fast indexed filtering
CREATE TABLE IF NOT EXISTS people (
    id   INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT UNIQUE NOT NULL COLLATE NOCASE
);

CREATE TABLE IF NOT EXISTS movie_credits (
    script_id      INTEGER NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    person_id      INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    role           TEXT NOT NULL, -- 'director' | 'writer' | 'producer' | 'actor'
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
    role       TEXT NOT NULL, -- 'studio' | 'distributor' | 'publisher'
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

-- Screenplay structural blocks (~0.3-2 KB each): fits cleanly inside D1 row/statement limits
-- and enables speaker/character, scene heading, and dialogue-vs-action filtering.
CREATE TABLE IF NOT EXISTS script_blocks (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    script_id      INTEGER NOT NULL REFERENCES scripts(id) ON DELETE CASCADE,
    block_index    INTEGER NOT NULL,
    line_start     INTEGER NOT NULL,
    line_end       INTEGER NOT NULL,
    scene_heading  TEXT NOT NULL DEFAULT '',
    block_type     TEXT NOT NULL DEFAULT 'action', -- 'dialogue' | 'action'
    character_name TEXT NOT NULL DEFAULT '',
    text           TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_blocks_script ON script_blocks(script_id, block_index);
CREATE INDEX IF NOT EXISTS idx_blocks_type   ON script_blocks(block_type, script_id);
CREATE INDEX IF NOT EXISTS idx_blocks_char   ON script_blocks(character_name COLLATE NOCASE, script_id);

-- External-content FTS5 index over script blocks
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

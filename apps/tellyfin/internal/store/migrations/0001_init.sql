-- Telegram channels TellyFin knows about. IDs never change; channels can disappear.
CREATE TABLE channel (
    id              INTEGER PRIMARY KEY,           -- Telegram channel id
    access_hash     INTEGER NOT NULL,
    username        TEXT,
    title           TEXT NOT NULL,
    indexed         INTEGER NOT NULL DEFAULT 0,    -- opted in with /index add
    status          TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'left', 'deleted', 'unreachable')),
    backfill_cursor INTEGER,                       -- backfill continues below this message id; 0 = from the newest; NULL when done
    last_message_id INTEGER NOT NULL DEFAULT 0,    -- newest message indexed; catch-up after a restart starts here
    updated_at      INTEGER NOT NULL
);

-- A movie or show, keyed on TMDB.
CREATE TABLE media (
    id             INTEGER PRIMARY KEY,
    kind           TEXT NOT NULL CHECK (kind IN ('movie', 'series', 'anime', 'other')),
    tmdb_id        INTEGER,
    imdb_id        TEXT,
    tvdb_id        INTEGER,
    title          TEXT NOT NULL,
    original_title TEXT,
    year           INTEGER,
    language       TEXT,
    created_at     INTEGER NOT NULL,
    UNIQUE (kind, tmdb_id)
);

-- Normalized names a media is known by; corrections land here so the next file matches directly.
CREATE TABLE alias (
    normalized_name TEXT NOT NULL,
    media_id        INTEGER NOT NULL REFERENCES media (id),
    source          TEXT NOT NULL CHECK (source IN ('user', 'tmdb', 'auto')),
    created_at      INTEGER NOT NULL,
    PRIMARY KEY (normalized_name, media_id)
);

-- One file, wherever it can be fetched from. The parsed_* columns are what the name says,
-- before identification; release_episode holds what the file turned out to be.
CREATE TABLE release (
    id            INTEGER PRIMARY KEY,
    file_name     TEXT NOT NULL,
    caption       TEXT,
    size          INTEGER,
    duration      INTEGER,
    resolution    TEXT,
    codec         TEXT,
    source_tag    TEXT,                            -- Web, Blu-ray, ...
    audio_langs   TEXT,                            -- comma separated ISO 639-1, or mul
    release_group TEXT,
    parsed_from   TEXT CHECK (parsed_from IN ('name', 'caption')),
    parsed_kind   TEXT CHECK (parsed_kind IN ('movie', 'episode')),
    parsed_title  TEXT NOT NULL DEFAULT '',
    parsed_year   INTEGER,
    parsed_season INTEGER,
    parsed_episode      INTEGER,                   -- first episode in the file
    parsed_episode_last INTEGER,                   -- last episode, for multi-episode files
    identified_by TEXT CHECK (identified_by IN ('user', 'session', 'alias', 'parser', 'tmdb')),
    confidence    REAL,
    status        TEXT NOT NULL DEFAULT 'new' CHECK (status IN ('new', 'identified', 'needs_input', 'dead')),
    created_at    INTEGER NOT NULL
);

-- Where a release can be downloaded from. Several per release: the same file in many channels or on many hosts.
-- chat_id has no foreign key: a file can come from a chat that is not an indexed channel (a DM, a forward).
CREATE TABLE release_source (
    id              INTEGER PRIMARY KEY,
    release_id      INTEGER NOT NULL REFERENCES release (id),
    type            TEXT NOT NULL CHECK (type IN ('telegram', 'host', 'url')),
    chat_id         INTEGER,
    message_id      INTEGER,
    file_unique_id  TEXT,                          -- Telegram document id: the same file forwarded anywhere keeps it
    grouped_id      INTEGER,                       -- Telegram album: files sent together
    posted_at       INTEGER,
    host            TEXT,
    url             TEXT,
    availability    TEXT NOT NULL DEFAULT 'unknown' CHECK (availability IN ('online', 'offline', 'unknown')),
    status          TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'dead')),
    last_checked_at INTEGER,
    created_at      INTEGER NOT NULL,
    UNIQUE (chat_id, message_id),
    UNIQUE (url)
);
CREATE INDEX release_source_release ON release_source (release_id);
CREATE INDEX release_source_unique_file ON release_source (file_unique_id);

-- One row per episode a release contains; a movie has one row with no season or episode.
CREATE TABLE release_episode (
    release_id       INTEGER NOT NULL REFERENCES release (id),
    media_id         INTEGER NOT NULL REFERENCES media (id),
    season           INTEGER,
    episode          INTEGER,
    absolute_episode INTEGER
);
CREATE UNIQUE INDEX release_episode_unique ON release_episode (release_id, media_id, IFNULL(season, -1), IFNULL(episode, -1));
CREATE INDEX release_episode_lookup ON release_episode (media_id, season, episode);

-- Search text for each release; rowid is release.id. Queries must quote the MATCH input.
CREATE VIRTUAL TABLE release_fts USING fts5 (
    title, aliases, file_name, caption,
    tokenize = 'trigram'
);

-- Questions a parked job asked, and your answers. Jobs themselves live in River's river_job table.
-- A row with no answer is a job waiting for you; the answer replaces the job's payload on its next run.
CREATE TABLE job_input (
    job_id      INTEGER PRIMARY KEY,               -- river_job.id
    question    TEXT NOT NULL DEFAULT '',
    answer      BLOB,
    asked_at    INTEGER NOT NULL,
    answered_at INTEGER
);

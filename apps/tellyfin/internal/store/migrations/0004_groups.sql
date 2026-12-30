-- A group: files you send while it is open are episodes of one show (/group).
CREATE TABLE file_group (
    id           INTEGER PRIMARY KEY,
    media_id     INTEGER NOT NULL REFERENCES media (id),
    opened_at    INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL,                -- it closes after 30 minutes without a file
    closed_at    INTEGER
);

-- A file sent while a group was open, numbered in the group from 1.
CREATE TABLE group_file (
    group_id   INTEGER NOT NULL REFERENCES file_group (id),
    n          INTEGER NOT NULL,
    name       TEXT NOT NULL,
    message_id INTEGER NOT NULL,                  -- the file you sent
    status_id  INTEGER NOT NULL DEFAULT 0,        -- its status message, the receipt /undo replies to
    job_id     INTEGER NOT NULL DEFAULT 0,        -- its download job
    state      TEXT NOT NULL DEFAULT 'in' CHECK (state IN ('in', 'alone', 'removed')),
    placed     TEXT NOT NULL DEFAULT '',          -- where it was filed in the library
    PRIMARY KEY (group_id, n)
);
CREATE INDEX group_file_status ON group_file (status_id);

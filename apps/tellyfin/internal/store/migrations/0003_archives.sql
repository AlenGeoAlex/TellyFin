-- Archive passwords that worked, tried first on the next locked archive: a channel tends to
-- use one password for all its posts.
CREATE TABLE archive_password (
    password  TEXT PRIMARY KEY,
    used_at   INTEGER NOT NULL
);

-- A question TellyFin asked in a message (an archive's password); a reply to that message
-- answers it. payload is what the asking job needs to go on, as JSON.
CREATE TABLE prompt (
    chat_id    INTEGER NOT NULL,                  -- the channel, or 0 for Saved Messages
    message_id INTEGER NOT NULL,
    kind       TEXT NOT NULL,
    payload    TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (chat_id, message_id)
);

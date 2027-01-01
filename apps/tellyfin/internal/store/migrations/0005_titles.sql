-- title_key is the parsed title normalized (media.Normalize), so the index page can group a
-- title's files however their names spell it. Rows from before are filled at startup.
-- fetched_at is when a download of the file finished, so a season download skips it.
ALTER TABLE release ADD COLUMN title_key TEXT;
ALTER TABLE release ADD COLUMN fetched_at INTEGER;
CREATE INDEX release_title ON release (title_key, parsed_year);

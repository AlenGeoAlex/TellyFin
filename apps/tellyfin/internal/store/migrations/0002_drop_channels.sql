-- A drop channel: every video or archive posted in it is downloaded, and its status is
-- replied under the post. Opted in with /drop add, independent of indexing.
ALTER TABLE channel ADD COLUMN drop_in INTEGER NOT NULL DEFAULT 0;

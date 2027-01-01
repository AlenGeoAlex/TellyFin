# TellyFin (Go) — Architecture

TellyFin gets films and series into Jellyfin from Telegram, file hosts and DLC containers.
You ask for something; TellyFin finds it, downloads it, names it the way Jellyfin expects
and refreshes the library. It does four jobs:

1. **Index.** It indexes the files posted in chosen Telegram channels and groups, so
   `/search` answers from your own copy instead of asking Telegram each time.
2. **Find.** `/search` answers from the local index. Anything not in it you fetch yourself
   and drop in: a file, a file-host link, a DLC, or a link to a DLC.
3. **Download.** Telegram files, native file hosts (Pixeldrain with your premium key, and
   others), DLC containers, and JDownloader as the last resort.
4. **File.** It identifies the title (guessit, then TMDB), moves the file into the library
   with Jellyfin's naming, and asks Jellyfin to refresh.

Everything is on demand: there is no watching for new episodes, no automatic quality
upgrades, and no Sonarr/Radarr. Either could be added later as one more adapter.

The userbot (your Telegram account, via gotd/td) is the only Telegram client. There is no
companion bot: commands and notifications go through your own chat ("Saved Messages"
or a control channel).

```
             ┌──────────── Telegram (userbot, gotd) ────────────┐
 channels ──▶│ indexer: live updates + backfill   commands/DLC  │◀── you
             └───────┬──────────────────────────────────┬──────┘
                     ▼                                  ▼
               ┌──────────┐   /search, /get, files, links, DLCs
               │  SQLite  │◀────────────────────────────┘
               │ (FTS5)   │
               └────┬─────┘
                    ▼
   search: local index
                    ▼
   job runner ─▶ download: telegram | pixeldrain | hosts | JDownloader
                    ▼
   identify (guessit → TMDB, aliases) ─▶ library (Jellyfin naming) ─▶ Jellyfin refresh
```

## Layout

```
cmd/tellyfin/        entrypoint and wiring: the only place that names concrete adapters
internal/media/      domain types: Title, Release, Location, Identified (no dependencies)
internal/config/     env config, validated at startup; one section per adapter
internal/logging/    slog setup, runtime log level, library adapters
internal/store/      SQLite, embedded migrations, all queries; River's pool and migrations
internal/jobs/       durable jobs on River       ── Handler[P]
internal/fetch/      downloading a location      ── Fetcher        (telegram, pixeldrain, filekeeper, jdownloader, http)
internal/hosts/      file hosts, one file each   ── Fetcher        (pixeldrain, filekeeper, direct links; downloads with grab)
internal/jdownloader/ JDownloader's local API    opens DLCs; the last-resort Fetcher for any other host
internal/archive/    RAR, 7z, zip                split and password-protected archives; pure Go readers
internal/download/   download, DLC, extract jobs tries a release's locations in order; /get, /status, /cancel, drop-ins, hints
internal/parse/      release names → fields      guessit child process (parser.py), JSON lines
internal/index/      the channel index           backfill and catch-up jobs, live posts, /index, /search
internal/identify/   which title is this         ── Step chain     (parser, explicit link, group, alias, scored TMDB search)
internal/metadata/   title information           ── Provider       (tmdb, on golang-tmdb; later tvdb, anilist)
internal/library/    the file job                names and moves videos into the library, duplicates, Jellyfin scans
internal/search/     finding releases            ── Provider       (local index; later live telegram, a Stremio addon)
internal/chat/       talking to you              ── Command (a cobra command), Messenger; Router reads Saved Messages
internal/web/        the index page              titles, channels, search, status, download buttons; /healthz (html/template, htmx, Pico.css, embedded)
internal/telegram/   gotd client, session, updates, history pages; implements chat.Messenger
```

### Extension points

Every extension point is a small interface in its package. An adapter lives in a subpackage
(e.g. `internal/fetch/pixeldrain`) and satisfies the interface just by having its methods:
it never imports the code that uses it. Adding one means writing that subpackage and adding
one line to the wiring in `cmd/tellyfin`.

Dependencies point inward: adapters depend on `media` and their own interface package, and
`media` depends on nothing. Packages are only created when they have real code in them.

## Data model

One SQLite file in `DATA_DIR` (a mounted volume). Our migrations are embedded and run at startup,
then River's. River uses its own one-connection pool to the same file, as its SQLite driver asks.

| Table | Purpose |
|---|---|
| `channel` | Telegram channel: id, access_hash, username, title, `indexed`, status (`active`/`left`/`deleted`/`unreachable`), backfill cursor, newest indexed message |
| `media` | A movie or show: kind (`movie`/`series`/`anime`/`other`), tmdb/imdb/tvdb ids, title, original title, year, language |
| `release.title_key`, `release.fetched_at` | The parsed title normalized, grouping the index page's titles; when a download of the file finished (migration 0005) |
| `alias` | Normalized name → media, with its source (`user`: a link, answer or group of yours; `tmdb`: a clear search match). `/alias` lists them, `/alias remove` forgets one |
| `file_group` | A group (`/group`): its show (a `media` row), when it was opened and last given a file, when it was closed |
| `group_file` | A file sent while a group was open, numbered from 1: name, the message you sent, its status message (the receipt), its download job, state (`in`/`alone`/`removed`) and where it was filed |
| `release` | One file: name, caption, size, duration, quality (resolution, codec, source, audio languages, group), status, and the `parsed_*` fields the name gives before identification (kind, title, year, season, first and last episode) |
| `release_source` | Where a release can be fetched from: a Telegram message (chat, msg, `file_unique_id` = Telegram document id, album `grouped_id`, posted time) or a host mirror (host, url, availability). Several sources per release |
| `release_episode` | One row per episode a release contains (season, episode, absolute episode). A movie gets a single row with no season or episode |
| `release_fts` | FTS5 (trigram) over title, aliases, file name, caption |
| `prompt` | A question TellyFin asked in a message (chat, message id, kind, the payload to go on with): an archive's password, what a file is, a duplicate, a group mismatch, which show a group is. A reply to that message answers it once |
| `archive_password` | Archive passwords that worked, with when last used; tried on the next locked archive |
| `river_*` | River's own tables (`river_job`, `river_queue`, ...), created by River's migrations. A job's kind, args, state, attempts, per-attempt errors and metadata (`parent_id`) live in `river_job` |

Conventions:
- Telegram IDs are stored as `INTEGER` (int64). A channel ID never changes. Channels and
  posts can disappear, so they get a status and are never hard-deleted.
- `media` and `alias` are never deleted when a source dies: identification knowledge
  outlives posts.
- The same `file_unique_id` from several channels is one release with several sources.

## Jobs

Jobs run on [River](https://riverqueue.com) with its SQLite driver (`riversqlite`, still marked
early testing by River). Handlers never import River: they implement `jobs.Handler[P]`, and
`jobs.Register` returns a typed `Queue[P]`. The wrapper lives in short files in `internal/jobs`.

| Ours | River |
|---|---|
| `Spec.Kind` | job kind and queue name (one queue per kind) |
| `Spec.Concurrency` | the queue's `MaxWorkers` |
| `Spec.MaxAttempts` (default 5) | `InsertOpts.MaxAttempts`; out of attempts is `discarded` |
| `Spec.Backoff` | the worker's `NextRetry` |
| `Spec.Timeout`, `Spec.StallTimeout` | ours: a context cause, so the error says "timed out" or "stalled" |
| `Permanent(err)`, bad payload | `river.JobCancel`: `cancelled` at once |
| `RetryAfter(err, d)` (flood waits) | `river.JobSnooze(d)`: no attempt used |
| `NeedsInput(err)` | question saved in `job_input`, then `river.JobCancel`. `Queue.Answer` stores the new payload and calls `JobRetry`; the worker runs with the answer |
| `EnqueueOptions.DedupeKey` | unique args, only among unfinished states (available, pending, running, scheduled, retryable) |
| `EnqueueOptions.ParentID` | `parent_id` in the job's metadata |
| `Runner.Running()` | ours: in memory, fed by `Job.Progress` |

One Go args type serves every kind: `river.AddWorkerArgs` registers a worker with an args value
whose `Kind()` returns the kind set at `Register` time.

- **Shutdown**: running jobs are cancelled and return `JobSnooze(0)`: back in the queue,
  attempt not counted.
- **Crash**: River's rescuer is set to 7 days so long downloads are never run twice. Instead, at
  startup TellyFin requeues everything still marked running (it is River's only client),
  through River's own driver calls. The interrupted attempt counts.
- **Retention**: cancelled jobs (which includes parked ones) are kept 30 days so you can still
  answer; completed jobs 24 hours, discarded 7 days (River defaults).

## Indexer

You opt channels in; their files become searchable without asking Telegram at search time.

- **Opt in:** `/index add @channel` (or a t.me link, or an id from `tellyfin peek --list`) looks the
  channel up once, stores it, and queues its backfill. `/index list` shows each channel's file count
  and backfill state; `/index remove` stops indexing and keeps the files already found.
- **Three ways in, all idempotent** (a message already stored is skipped, so they may overlap):
  - **Live:** gotd's updates manager delivers new channel posts while TellyFin runs. Its state is
    kept in `DATA_DIR/updates.json`, so after a restart Telegram is asked for what was missed.
  - **Backfill** (`index_backfill` job): reads an opted-in channel from its newest message to its
    first, one 100-message page every 2 s, and saves its place after every page, so it resumes
    after a restart. One runs at a time; a flood wait over a minute ends the attempt with "retry
    after". About 3 minutes per 10,000 messages.
  - **Catch-up** (`index_catchup` job): reads what a channel posted after its newest indexed
    message. Queued at startup for every indexed channel, and when Telegram reports a gap too
    long to replay.
- **What is stored:** video files and archives only (stickers, photos-as-files and apps are skipped),
  as a `release` with the parsed fields, plus one `release_source` per message. The same file
  forwarded into several channels keeps its Telegram document id, so it is one release with several
  places. Album membership (`grouped_id`) is kept for identification later.
- **Commands are cobra commands**, the same library as the `tellyfin` CLI: cobra parses and checks
  arguments, finds subcommands and suggests a near miss; `/help` and usage are cobra's information
  written as chat text. Each message gets a fresh command tree, so commands never share parsed state.
- **Commands are typed in your Saved Messages.** Only messages starting with `/` are read, and
  TellyFin's own replies never start with one. `/help` lists the commands.
- **`/search <query>`:** the query goes through the same parser, so `silo s2e4` or `kombuseevi 2025`
  become filters (a file with episodes 3–5 answers a search for episode 4). Candidates come from the
  FTS5 trigram index (any shared trigram), then must contain at least 60% of the query's trigrams,
  which tolerates a missing or wrong letter. Results are grouped by title and year, best quality
  first, each file with its `#id`, episode, quality, languages, size and channel.

### Index page

A web page served by the bot itself on `HTTP_ADDR` (default `:8080`; empty turns it off).
Everything it needs (templates, htmx 2.0.4, Pico.css 2.0.6, a small stylesheet) is embedded in the
binary, so it needs no build step and no internet.

- **Titles** (`/`): the index grouped by title, newest post first, with a filter. Files are
  grouped by their parsed title normalized (`release.title_key`: "THUDARUM", "Thudarum" and
  "thudarum" are one) and year; a file naming no year joins its title's only year, and stays apart
  when there are several ("Drishyam" 2013 and 2021). Each row: movie or series, files, qualities,
  languages, channels, newest post.
- **A title** (`/title?k=…&y=…`): a movie's versions, each with its posts and a Download button;
  a series' seasons, each episode with its versions (a pack appears under every episode it has).
  ✓ marks a file downloaded before (`release.fetched_at`, set when its download finishes).
- **Season and series download**: pick seasons, quality and language; the page shows the plan
  before anything is queued. Per episode it takes the best version: the quality picked (else the
  highest), the language picked, a single episode before a pack, the one posted in most places,
  then the smaller. Episodes downloaded before are skipped, and a pack chosen for one episode
  covers the others it has. An episode with nothing matching gets the best there is, marked ≠.
  Episodes with no season ("Ep 04") count as season 1.
- **Downloads** queue the file exactly as `/get #id` does: status message in Saved Messages, then
  identification and filing. They are POSTs, refused when the browser says they come from another
  site (Go's `http.CrossOriginProtection`), so a page elsewhere cannot queue downloads through
  your Access session.
- **Channels** (`/channels`, `/channels/{id}`): every indexed or drop channel with its backfill
  progress (how far below the newest message id the backfill has reached); a channel's files,
  newest first, loading as you scroll, each linking to its post in Telegram.
- **Search** (`/search?q=`): as you type, through the same parsing and ranking as `/search`.
- **Status** (`/status`, refreshing every 5 seconds): the Telegram connection; questions waiting
  for your reply (passwords, which title, duplicates, group mismatches); running jobs with their
  progress; queued jobs and retries with the last error; channels still backfilling; and jobs
  that finished lately (River keeps done jobs a day, failed and cancelled ones a week).
- **`/healthz`**: `ok`, or 503 while Telegram is disconnected.

It has no login: it is reached only through the Cloudflare tunnel (a route such as
`tellyfin.alenalex.me` → `http://tellyfin:8080`), behind Cloudflare Access, and no port is published
on the VPS. Containers on the same Docker network can reach it, including its download buttons.
If that ever matters, or the page gets more controls (pausing a backfill, removing a channel), it
should sign you in itself, with Zitadel over OpenID Connect, since Access's home-network Bypass
sends no token.

## Downloads

- **Ways in:** `/get #137` (several at once: `/get 130 131`) for files found with `/search`; a
  file you send or forward to Saved Messages (a drop-in); a **link** you send there (a file host's
  link, or a direct link to a video, archive or DLC; other links are left alone); or a file posted
  in a **drop channel**. A DLC file or link opens into one download per file it holds (below).
  Only videos and archives count: plain messages, GIFs, stickers, photos and other files are ignored. Each gets a status message, replying to
  your message, that is edited as the download goes (at most every 5 s, since edits are API calls):
  `⬇️ name / 42% · 1.2 of 2.9 GB · 8.1 MB/s · 3 min left / job 57 · /cancel 57`.
- **The `download` job** (`DOWNLOAD_CONCURRENCY` at once, default 2; 5 attempts; a stall of
  3 minutes ends an attempt; only moving bytes, or the wait before the first byte, count as
  progress, since fetchers report on a clock) is a mirror chain: it tries the locations in `HOST_PRIORITY` order
  (default `telegram,pixeldrain.com,filekeeper.net`; unlisted hosts last) through the first
  `fetch.Fetcher` that can handle each, and the first that works wins.
  - `fetch.ErrGone` (deleted message, removed upload, a web page instead of a file) and
    `fetch.ErrUnsupported` (a captcha, a password page, a refused sign-in) skip the location for
    good; a dead Telegram post is marked so it is never tried again.
  - Any other failure also moves on to the next location. If every location failed that way, the
    attempt fails and is retried later. If only skips are left, the job gives up at once.
  - A cancel, a stall, shutdown or a Telegram flood wait ends the attempt at once.
- **Resume:** each location has its own partial file, `DOWNLOAD_DIR/.tellyfin-<job>-<location>.part`,
  kept between attempts and restarts, so a retry continues each mirror where it stopped and two
  mirrors' bytes never mix. They are removed when the file is done, on cancel and after the last attempt.
  A finished file is renamed to its own name in `DOWNLOAD_DIR` (` (2)` added rather than replacing).
- **A download only downloads.** Naming for Jellyfin, moving into the library and the refresh are a
  separate job (the `file` job, see *Library*), which the download queues for a finished video; an
  extraction queues one per video it unpacked. Each can fail and retry on its own: a full library
  disk never means downloading again.
- **Telegram files** come through gotd's client downloader: parts go to Telegram's media-only
  servers of the file's DC (faster than the regular ones), several in flight, and an expired file
  reference is refreshed from the message. File-part requests skip TellyFin's 1 request/s pace,
  which would cap a download at about 0.5 MB/s; flood waits still apply to them.
- **File hosts** (`internal/hosts`, one file per host, since each signs in its own way), all
  downloading with [grab](https://github.com/cavaliergopher/grab), which resumes a partial file
  (HEAD to learn whether the server takes ranges, then a Range GET). A `BeforeCopy` hook refuses a
  web page sent in place of a file, and a resume the server did not honor (grab would append a whole
  file after the partial one; the partial file is dropped and the next attempt starts over):
  - **Pixeldrain:** the API, signed in with `PIXEL_DRAIN_API_KEY` (basic auth, empty user) when set,
    which lifts the free speed and daily limits. Looks up a dropped link's name and size first.
  - **FileKeeper:** a direct link from the API with `FILEKEEPER_API_KEY`; without a key, or if that
    fails, the visitor's path: the file page (keeping its session cookie), its countdown, then the
    download form. A captcha or password page is `ErrUnsupported`: TellyFin does not solve captchas.
  - **Direct links:** any http(s) link no host claimed, with nothing to sign in. A web page instead
    of a file is `ErrGone`.
  - **JDownloader, the last resort** (when `JDOWNLOADER_URL` is set): a host link no native
    fetcher takes (gofile, send.now, ...) is handed to JDownloader, which downloads it into
    `<shared>/.incoming/<token>`; TellyFin follows its download list, then moves the largest file
    out. A link JDownloader reports offline is `ErrGone`; one stuck on a captcha for 2 minutes is
    `ErrUnsupported`; a skipped link fails the attempt. The attempt's links and folder are removed
    from JDownloader afterwards, whatever happened, so a retry starts over there. Being a
    `fetch.Fallback`, it is never chosen while a native fetcher can take a link, and a link only it
    would take does not count as a download link in a message.
  A dropped link is checked first where the host allows it, so a dead link is answered at once.
  Each link in a message is its own download, not a mirror of the others.
- **DLC containers** are their own job, `dlc` (one at a time, 3 attempts), which downloads
  nothing but the container: it fetches the `.dlc` (from Telegram or a URL) into the shared
  folder, has JDownloader decrypt it (`file://` link into the link grabber; JDownloader holds the
  DLC keys), and groups the links into files: a DLC lists each file once per host, so links with
  the same resolved name are one file, and a link whose name JDownloader could not resolve joins
  the one file whose size matches (exactly, else within 0.01%, as hosts round). Offline links are
  dropped. Each file is queued as a normal `download` job with its mirrors as locations, so
  Pixeldrain and FileKeeper mirrors download natively and the rest through JDownloader; each gets
  its own status message under the DLC. The links are removed from JDownloader's link grabber
  again. A file already queued from another DLC (dedupe on name and size) joins that job.
  The DLC's own status message lists the files and their hosts.
- **Hints** (`download.ParseHints`), read from a dropped file's caption, the message with a link,
  the text after `/get`'s numbers (`/get #140 pwd 671 e3`) and, for `/get`, the indexed post's
  caption (typed hints win): `pwd 671` (`pw`, `pass`, `password`, `password: 671`), episodes
  (`e3`, `e3-5`, `s02e04`, `ep 7`) and a TMDB or IMDb link (kept on the download for the library
  step). Links are removed before reading, and an `e` must start a word, so `E-AC3` or a link's
  path is not an episode. A DLC passes its hints to every file it queues.
- **Archives** (`internal/archive`: rardecode for RAR 4/5, sevenzip, a zip reader with ZipCrypto
  and AES; pure Go, no unrar or 7z binary) are their own job, `extract` (one at a time, 3 attempts):
  - A finished `.rar`/`.zip`/`.7z` or archive part (`.partN.rar`, `.rar`+`.rNN`, `.7z.NNN`) is
    moved into its pack folder, `DOWNLOAD_DIR/.pack-<key>`, keyed by the chat and the archive's
    name without part numbers, so parts dropped one by one meet. The download that completes the
    set queues the extraction: with the parts known (a DLC lists them) when all are there;
    otherwise when the first part is there and the archive opens without a missing part.
  - The password: the hint's, then none, then the 10 most recently used ones that worked (a
    channel tends to reuse one), each checked by decompressing the first 1 MiB (7z and old RAR
    have no quick password check). If none opens it, the status message becomes "🔒 locked:
    reply with its password" (stored in `prompt`); a reply to it, in Saved Messages or the drop
    channel, queues the extraction again with that password. A password that worked is
    remembered (`archive_password`).
  - Extracted: videos and subtitles, not samples, and with episode hints only those episodes
    (each name read by the parser; subtitles kept). Folders inside are dropped. The files are
    placed in `DOWNLOAD_DIR` like downloads and the pack folder is removed. On failure the parts
    stay for a retry or a look.
- **Episode packs:** a DLC with episode hints queues only the videos with those episodes (the
  rest are counted in its status); its archive parts are all downloaded and the extract job picks
  the episodes out.
- **Folders.** JDownloader runs in its own container, so `JDOWNLOADER_DLC_PATH` (TellyFin's path)
  and `JDOWNLOADER_DLC_CONTAINER_PATH` (JDownloader's path, default the same) name one shared
  folder, used for DLC files in and JDownloader's downloads out. If it is on another disk than
  `DOWNLOAD_DIR`, moving a finished JDownloader file out is a copy.
- **Drop channels** (`/drop add|list|remove`, stored as `channel.drop_in`): a channel you share
  with friends. Every video or archive posted there downloads, whoever posted it (a channel usually
  doesn't say who posted), and its status is replied under the post in the channel, so everyone sees
  it. Commands stay in Saved Messages. A channel can be a drop channel and indexed at once.
- **Duplicates:** Telegram gives no content hash, but a file keeps its document id however often it
  is forwarded. The index stores one release per document with every place it was posted. Downloads
  are deduplicated by document id while one is queued or running, so the same file dropped twice, or
  dropped and `/get` at once, is one job. A re-uploaded copy has a new id; the library step's "keep
  both, replace or skip" question catches it.
- **`/status`** lists running downloads, DLCs and extractions with their progress and the queue (with retry times);
  **`/cancel <job>`** stops one at once.

## Identification

`internal/identify` is a chain of steps sharing one guess; the first step that is sure wins:

1. **Parser**: guessit reads title, year, kind, season, episodes, quality and languages (see
   *Name parser*). It never decides the title itself.
2. **Link**: a TMDB or IMDb link or id (`themoviedb.org/tv/123`, `tt123`) from the caption, `/get`'s
   hints, or your answer is looked up and trusted.
3. **Group**: a file sent while a group is open is the group's show (see *Groups*).
4. **Alias**: the parsed name, normalized, looked up in `alias`. A name two titles share (two films
   called *Kadhal*) is used only when the year tells them apart.
5. **TMDB search**, scored: the parsed title is searched with its year and without it (a release's
   year is often off by one, or a later season's), and each result is scored:
   - 65% how alike the names are (edit distance on normalized names, the closest of its title,
     original title and alternative titles); 25% the year (same 1, ±1 0.8, unknown 0.5, further 0);
     10% TMDB's own order.
   - When no result's name is close, the top 3's alternative titles (regional and translated) are
     fetched and scored too.
   - The best is taken at 0.8 or more and at least 0.08 ahead of the next. So an exact name with the
     right year is taken, *Darker* loses to *Dark*, an exact name 15 years off is asked, and two
     films of one name with no year in the release are asked.
   - Without `TMDB_API_KEY`, the parsed title is used as it is.
6. Otherwise **you are asked** (`needs_input`): the status message lists the best 5, numbered, and
   you reply with a number or a link. A show also needs an episode number, or it is asked.

**Learning.** A title you gave (link, answer, group) or a clear TMDB match is written to `alias`
under the parsed name, so the next episode matches at step 4 without asking TMDB or you. What you
taught replaces what TMDB said. A wrong one is removed with `/alias remove <name>`.

### Name parser

guessit (Python, LGPL) runs as one long-lived child process of the Go binary, inside the same
container (`internal/parse/parser.py`, embedded in the binary; `PARSER_PYTHON` names the Python,
default `python3`). They talk over the child's stdin and stdout, one JSON object per line:

    ← {"ready": true}
    → {"id": 7, "name": "@WMR_Aasai.1995.Tamil.DVDRip.x264.mkv", "caption": ""}
    ← {"id": 7, "result": {"used": "name", "kind": "movie", "title": "Aasai", "year": 1995, "languages": ["ta"], ...}}

- It is a plain function call from Go (`parser.Parse(ctx, name, caption)`), about 7 ms, not a job.
  Calls are handled one at a time. A child that dies, hangs past 10 s or answers out of step is
  killed and a fresh one started on the next call. `tellyfin` parses one name at startup, so a
  missing guessit stops it at once with a clear message.
- **Cleanup before guessit** (each found in real names): non-breaking spaces and newlines become
  spaces; emoji and `©` are dropped; `#` from caption hashtags is dropped; names separated by
  underscores get dots; leading `_`/`.` junk is dropped; `BR`/`Br` means BluRay, never Brazil; a
  leading `S01E03` is moved after the title. A file name cut short (`Harry.Potter.And.The...H.265`)
  or without year/episode/resolution is replaced by the caption's first line when that looks like a
  release name. A leading number (`232.A.Fistful.of.Dollars`) is kept on purpose: removing it
  would break titles like *300*.
- **Fallbacks after guessit:** if no language was labelled, language words in the name are used
  (`Crime.302.2026.Malayalam.DS4K…MMAX` hides it from guessit); if a leading `@tag_Title` swallowed
  the title, it is parsed again with the tag ending at the underscore.
- **Allowed languages** are only those the channels use (Indian languages, en, ja, ko, zh, mul):
  every extra one is a chance to misread a title (`ar` turned *Star* into subtitles).
- What guessit is taught, all data the bot owns:
  - **Languages** with their short forms (`ml`: Malayalam, Mal, Mala; `en`: English, Eng; ...),
    from a languages file; these also give the file's language for folder naming.
  - **Channel tags** (`@MM_New`, `www.1TamilMV.*`, `[TamilBlasters]`): a leading `@tag` is
    labelled by a rule today. Later: the list you keep with `/tag add` and `/tag remove`. Most files arrive as forwards, so the bot also learns the
    original channel's username and title from a forward's origin when the channel does not hide
    it, and later suggests tags that many unknown names start with. Changes are sent with
    `configure` while the bot runs, so no restart is needed.
  - **Extra rules:** `2nd Season`, `Part Four` style episodes, a useless file name (`Ep 07`,
    `video_2024...`) falls back to the caption, and a year only in the caption is used.
  - **Hints** per call: `expected_title` from an open group or a saved alias, and `type`.
- `/parse <name>` shows which part of the name became which field, for debugging a bad match.
- `internal/parse/testdata/names.jsonl` holds 202 real names from a channel, with the expected
  title, year, kind, season, episodes and languages; the tests run them through the real child
  process (`TELLYFIN_TEST_PYTHON=/path/to/python go test ./...`), so every rule change is
  checked against all of them. Not built yet: `/parse <name>`, `/tag`, `configure`, hints.

### Groups

`/group <show>` (a name, "Dark 2017", or a TMDB/IMDb link) settles the show once and opens a group.
An unclear name is answered with TMDB's candidates, numbered; you reply with a number or a link. Every
video you then send to Saved Messages (a file, a link, `/get`, a DLC's videos) is numbered into the
group, and only its episode number is read from its name. A group closes with `/group done`, when
another is opened, or after 30 minutes without a file. Drop channels and archives are never grouped.

Mistakes are expected, so each file can leave the group:

- **Mismatch check.** A file whose parsed title is clearly not the group's show (by edit distance,
  whole-word containment, its alternative titles and learned aliases) is not added silently: its
  status asks "This looks like *Silo*, not *Dark (2017)*. Reply add, alone or skip". A name with no
  title at all ("Ep 04") is the group's.
- **Receipt and undo.** Each file's status message says "📎 Dark (2017) · group file 3 · reply /undo
  to take it out". `/undo` as a reply to it (alone: the last file still in a group) takes the file
  out: its download is cancelled, and a file already filed is deleted from the library (Jellyfin
  scans). `/undo alone` keeps the file and identifies it on its own instead, re-filing it if it was
  already placed. A file taken out while it was still downloading is deleted when its file job runs.
- `/group show` lists the last group's files and what became of each; `/group remove <n> [alone]`
  is `/undo` by number.

## Library

The `file` job (one at a time, 5 attempts) takes a finished video from `DOWNLOAD_DIR`:

- **Identify** (`internal/identify`, a chain that stops at the first confident step): guessit reads
  title, year, kind, season, episodes, resolution and languages; a TMDB or IMDb link you gave (hint)
  is looked up and wins; otherwise TMDB is searched with the parsed title, year and kind, and the
  first result whose title or original title is the parsed one (case, punctuation and a leading
  "the" ignored), with the year off by at most one, is taken. Without `TMDB_API_KEY` the parsed
  title is used as it is. A show also needs an episode number.
  - **Not sure** (no clear TMDB match, no title, a show without an episode): the file waits in
    `DOWNLOAD_DIR` and its status message asks "❓ I can't tell what this is", listing TMDB's top 5
    numbered, as links. Reply with a number or a TMDB or IMDb link and it is filed.
- **Naming** comes from `MOVIE_PATH` and `SERIES_PATH` under `MEDIA_ROOT`, the TypeScript bot's
  settings and placeholders, with its templates as the defaults so the library keeps its layout:
  `movies/{LANGUAGE_NAME}/{TITLE} ({YEAR})/{TITLE} {YEAR}.{EXT}` and
  `shows/{LANGUAGE_NAME}/{TITLE} ({YEAR})/Season {SEASON_PAD}/{TITLE} {SEASON_EPISODE}.{EXT}`.
  - Placeholders: `TITLE`, `ORIGINAL_TITLE`, `YEAR`, `LANGUAGE_NAME` (TMDB's original language in
    English, "Malayalam"; else the name's), `LANGUAGE_CODE`, `TMDB_ID`, `IMDB_ID`, `SEASON`,
    `SEASON_PAD`, `EPISODE`, `EPISODE_PAD`, `SEASON_EPISODE` (`S01E03`, `S01E01-E02` for a double
    episode), `RESOLUTION`, `EXT`. An empty one leaves nothing behind (`()`, `[tmdbid-]`, ` - `).
    Startup refuses an unknown placeholder or a series template without the episode.
  - Jellyfin's own layout (`Movies/{TITLE} ({YEAR}) [tmdbid-{TMDB_ID}]/...`) works too.
  - **Existing folders are reused**, so a show stays in one folder: one that differs in case
    (`malayalam`), in a `[...]` tag, or by a year only one of them has (`Dark` and `Dark (2017)`).
    Two different years are two titles (a remake).
- **Duplicates.** Before moving, the target folder is checked: for an episode, a video with any of
  its episode numbers (`S01E03`, or a double `S01E02-E03`); for a movie, any video in its folder.
  If one is there, the status asks "already in the library", listing it and its size against this
  download, and you reply **keep** (filed beside it as `... - 1080p.mkv`), **replace** (the old one
  and its subtitles are deleted) or **skip** (this download is deleted).
- **Moves.** A rename when `DOWNLOAD_DIR` is on the library's disk; across disks a copy to a
  temporary name, then a rename, so Jellyfin never sees half a file. Subtitles named after the
  video (`Show.S01E03.en.srt`) go with it. A name already taken is never overwritten without
  your answer.
- **Status.** A download's status message ends as "📚 Dark (2017) S01E03 is in the library:
  shows/German/...". Videos from an archive are filed quietly; a question or failure for one comes
  as a reply to the extraction's message.
- **Jellyfin scan.** After a file is placed TellyFin asks Jellyfin to scan (`POST /Library/Refresh`
  with `JELLYFIN_URL` and `JELLYFIN_API_KEY`), at most once a minute, so a season filed in a row is
  one scan. Without both it doesn't ask.
- Questions (an archive's password, what a file is, a duplicate) are kept in the `prompt` table
  by message, so a reply answers them even after a restart. A reply that isn't an answer ("maybe")
  gets a hint and the question stays open.

- **SQLite FTS5 MATCH input** must be quoted (`MATCH '"bad.s01"'`) or punctuation causes
  syntax errors.

## Drop-ins

What you send TellyFin directly, which skips search:
- **A media file**, sent or forwarded: downloaded from Telegram.
- **A file-host link** (Pixeldrain with your premium key, other native hosts, else JDownloader).
- **A DLC file**, or **a link to a DLC** (e.g. a filecrypt container's DLC download): TellyFin
  fetches the `.dlc`, decrypts it into host links, and downloads those.
- **Hints in the caption or a reply:** a TMDB/IMDb link, `pwd 671` for a password-protected
  archive, or an episode (`e3`) to take one file out of a pack.

Two things the download path handles for these:
- **Episode packs.** A DLC or container often holds a whole season. TellyFin lists what's inside
  and takes all of it, or only the episodes you named.
- **Archive passwords.** A `.rar`/`.zip` is unpacked with the password you gave. If it's locked and
  no password was given, the job stops and asks you for it. A password is remembered per release.

### Later, maybe: a Stremio addon source

Not planned for now. A Stremio addon such as Sootio (self-hosted) could be a search fallback:
every addon answers `GET <addon>/stream/<type>/<imdb id>.json` with file-host links. Sootio's
MkvDrama provider gets past Cloudflare checks and ad shortlinks to reach viewcrate/filecrypt
containers, but skips other link types (exe.io), so it would only ever be a convenience next
to the drop-ins above.

## Deployment

- **Image** (`apps/tellyfin/Dockerfile`, ~60 MB): the static Go binary (pure-Go SQLite, no C
  library) on `python:3.12-slim` with guessit pinned to 4.5.5, the version the name tests run on.
  `DATA_DIR=/data`, JSON logs, runs as root like the TypeScript bot so library files keep their owner.
  `.dockerignore` keeps `data/` (the session) out of the build. The `docker-publish` workflow builds
  it on a `v*.*.*` tag as `alenalex/tellyfin:<version>` for amd64 and arm64; the TypeScript bot's
  last image, `0.0.13`, stays there for a rollback.
- **Volumes** (`Infra/jellyfin/docker-compose.yml`): `/opt/tellyfin/data:/data` (database and
  session), `/opt/tellyfin/config:/config:ro` (the old `language.json`) and the media disk at
  `/media` (`MEDIA_ROOT=/media`). The working folders are on the media disk too, so filing is a
  rename: `DOWNLOAD_DIR=/media/.tellyfin/downloads` and the JDownloader folder
  `/media/.tellyfin/jdownloader`, which JDownloader sees as `/output/.tellyfin/jdownloader` (its
  existing `/output` mount of the same disk). At startup TellyFin puts a `.ignore` file in each
  working folder inside `MEDIA_ROOT`, so Jellyfin never scans half-downloaded files.
- **Settings carried over** from the TypeScript bot under the same names: `API_ID`, `API_HASH`,
  `TMDB_API_KEY`, `JELLYFIN_URL`, `JELLYFIN_API_KEY`, `LANGUAGE_JSON_PATH` (folder names for
  `{LANGUAGE_NAME}`, e.g. `malayalam`), `MEDIA_ROOT`, `MOVIE_PATH`, `SERIES_PATH`,
  `JDOWNLOADER_URL`, `JDOWNLOADER_DLC_PATH`, `PIXEL_DRAIN_API_KEY`, `FILEKEEPER_API_KEY`,
  `HOST_PRIORITY`, `DOWNLOAD_CONCURRENCY`. Dropped: `RUN_AS` (now `tellyfin login`),
  `SESSION_STRING` (a session file in `/data`), `LLM_MODEL_PATH` (guessit replaced the model),
  `FORWARD_CHANNELS` (now `/drop add`), `MAX_CONCURRENT_DOWNLOADS`, `JDOWNLOADER_OUTPUT_PATH`.
- **Telegram account safety.** TellyFin runs on a personal account, so it errs on the slow side:
  - Every API call goes through a rate limiter (start at one request per second, with a small burst)
    and gotd's flood-wait middleware, which waits out `FLOOD_WAIT_X` instead of retrying early.
  - A flood wait longer than a minute ends the job's attempt with "retry after X", not a sleep in a worker.
  - Backfills run one channel at a time, one 100-message page every 2 seconds, and pause on any flood wait.
  - Username lookups are cached in `channel` and never repeated; joining channels is manual only.
  - Live status messages are edited at most every 5 seconds.
  - The client never marks messages read or sets the account online on its own (API terms 1.4).
- **Session.** TellyFin logs in with its own device session (`tellyfin login`), separate from the
  TS bot's, so both can run side by side until cutover; the old session can then be ended from
  Settings → Devices. Never copy one session into two clients: two clients on one auth key
  cause `AUTH_KEY_DUPLICATED` and Telegram revokes the key.
- **Commands.** `tellyfin` (or `tellyfin run`) runs the bot and exits non-zero if the session is
  missing or Telegram ends it, so it never retries a dead login. `tellyfin login` asks for the
  phone, the code and the two-step password on the terminal:
  `docker compose run --rm -it tellyfin login`.
  `tellyfin peek --list` lists your channels; `tellyfin peek <channel>` saves a channel's recent
  file posts (metadata only) to `DATA_DIR/peek-<id>.jsonl`, at the backfill pace, for inspecting real names.

## Cutover from the TypeScript bot

The library layout, TMDB key and Jellyfin settings carry over, so files land in the folders the old
bot made. Steps, on the VPS unless said:

1. **Publish the image** (from your machine): push a `v1.0.0` tag; the workflow publishes
   `alenalex/tellyfin:1.0.0`.
2. **Prepare:** `mkdir -p /opt/tellyfin/data`, and pull the Infra repo's new compose file. Don't
   start the service yet. `/opt/tellyfin/config/language.json` is already there.
3. **Log in** while the old bot keeps running: `docker compose run --rm -it tellyfin login` asks for
   the phone, the code and the two-step password. It is a new device session, separate from the old
   bot's `SESSION_STRING`; never reuse that string.
4. **Switch** once the old bot is idle (nothing downloading: its JSON queue is not carried over, so
   resend anything still queued): `docker compose up -d tellyfin` replaces the container. Both bots
   must not run at once, or each drop is downloaded twice.
5. **Set up** in Saved Messages:
   - `/drop add <channel>` for each friends' channel. The old `FORWARD_CHANNELS` were basic group
     chats, which TellyFin does not read: upgrade such a group to a supergroup in Telegram (its
     settings offer it; making history visible to new members does it too), then `/drop add` it.
   - `/index add <channel>` for channels to search; each backfills slowly in the background.
6. **Check** with one small episode sent to Saved Messages: its status should go from ⬇️ to
   "📚 … is in the library" in the show's existing folder, and Jellyfin should scan within a minute.
   `/status` lists what runs.
7. **Roll back** if needed: `git revert` the compose change and `docker compose up -d tellyfin`. The
   old bot's session still works until you end it.
8. **After a week** without a rollback: end the old bot's session in Telegram (Settings → Devices).
   `/opt/shared` is then unused by TellyFin.

Worth a look on the day: if a Tdarr library watches all of `/media`, exclude `/media/.tellyfin`, or
it may pick up a finished download in the minute before it is filed.

## Delivery order

1. Core, one reviewed step at a time:
   - skeleton and interfaces *(done)*
   - config and logging *(done)*
   - store and migrations *(done)*
   - job runner *(done, on River)*
   - Telegram client and login *(done)*
2. Indexer: channel opt-in, live and backfill indexing, parser, FTS search command *(done)*.
3. Download path, in four reviewed parts:
   - Telegram source: `/get`, drop-ins, live status, resume, `/status`, `/cancel` *(done)*
   - file hosts and the mirror chain (Pixeldrain premium, FileKeeper, direct links), links as
     drop-ins *(done)*
   - JDownloader, DLC files and DLC links *(done)*
   - episode packs, archive passwords, caption hints *(done)*
4. Library: Jellyfin naming, moves, duplicates, Jellyfin refresh *(done)*.
5. Identification depth: TMDB scoring, aliases, groups, `needs_input` flow *(done)*.
6. Cutover from the TS bot: image, compose, settings carried over, runbook *(done; the switch itself is yours)*.

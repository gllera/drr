-- traces.db (D176): the recorder's own store, never part of drr.db.
-- Blobs are gzip, once per sha256 of the raw bytes; inputs and items point at
-- them by sha.
CREATE TABLE fetches (
	id        INTEGER PRIMARY KEY,
	feed      INTEGER NOT NULL,
	at        INTEGER NOT NULL,
	version   TEXT NOT NULL,
	url       TEXT NOT NULL,
	ingest    TEXT NOT NULL,
	pipe      TEXT NOT NULL, -- JSON array of tokens
	lang      TEXT NOT NULL,
	summarize INTEGER NOT NULL
);

CREATE TABLE inputs (
	fetch INTEGER NOT NULL REFERENCES fetches(id) ON DELETE CASCADE,
	seq   INTEGER NOT NULL,
	kind  TEXT NOT NULL, -- http|ai|shell|ingest|selfhost|reference
	key   TEXT NOT NULL,
	meta  TEXT NOT NULL, -- JSON
	blob  TEXT,
	guid  INTEGER,
	PRIMARY KEY (fetch, seq)
);

CREATE TABLE items (
	fetch    INTEGER NOT NULL REFERENCES fetches(id) ON DELETE CASCADE,
	guid     INTEGER NOT NULL,
	article  INTEGER,
	title    TEXT NOT NULL,
	link     TEXT NOT NULL,
	item     TEXT NOT NULL, -- blob sha
	notes    TEXT NOT NULL, -- JSON
	stripped TEXT NOT NULL, -- JSON array of what #strip removed (D177)
	dropped  TEXT NOT NULL,
	hash     TEXT NOT NULL,
	why      TEXT NOT NULL, -- ''|sample|note|keep
	until    INTEGER NOT NULL,
	coverage REAL,
	report   TEXT, -- blob sha
	PRIMARY KEY (fetch, guid)
);

CREATE TABLE blobs (
	sha  TEXT PRIMARY KEY,
	data BLOB NOT NULL, -- gzip
	size INTEGER NOT NULL
);

CREATE TABLE keeps (
	feed INTEGER PRIMARY KEY,
	n    INTEGER NOT NULL
);

CREATE TABLE meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

-- The sha columns, so Prune's unreferenced-blob delete searches instead of
-- scanning (the partial predicates are repeated in its NOT EXISTS).
CREATE INDEX inputs_blob ON inputs(blob) WHERE blob IS NOT NULL;
CREATE INDEX items_item ON items(item);
CREATE INDEX items_report ON items(report) WHERE report IS NOT NULL;
CREATE INDEX items_until ON items(until);
CREATE INDEX fetches_feed_at ON fetches(feed, at);

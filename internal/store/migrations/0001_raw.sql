CREATE TABLE raw_versions(
  endpoint TEXT NOT NULL, key TEXT NOT NULL, fetched_at TEXT NOT NULL,
  http_status INTEGER NOT NULL, body_json TEXT, body_sha256 TEXT NOT NULL,
  PRIMARY KEY(endpoint, key, fetched_at));
CREATE VIEW raw_latest AS SELECT * FROM raw_versions r WHERE fetched_at =
  (SELECT MAX(fetched_at) FROM raw_versions WHERE endpoint=r.endpoint AND key=r.key);
CREATE VIEW raw_latest_nonempty AS SELECT * FROM raw_versions r WHERE body_json IS NOT NULL AND fetched_at =
  (SELECT MAX(fetched_at) FROM raw_versions WHERE endpoint=r.endpoint AND key=r.key AND body_json IS NOT NULL);
CREATE TABLE sync_state(endpoint TEXT PRIMARY KEY, backfill_cursor TEXT, oldest_date TEXT, done INTEGER NOT NULL DEFAULT 0, updated_at TEXT);
CREATE TABLE sync_errors(at TEXT NOT NULL, endpoint TEXT, key TEXT, message TEXT NOT NULL);
CREATE TABLE sync_runs(started_at TEXT PRIMARY KEY, finished_at TEXT, ok INTEGER, requests INTEGER, error TEXT, auth_failed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE meta(k TEXT PRIMARY KEY, v TEXT);

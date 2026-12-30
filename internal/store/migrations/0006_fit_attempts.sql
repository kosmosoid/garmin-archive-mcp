-- Failed FIT downloads per activity, so known activities without a FIT file
-- are retried by later runs, but at most 3 times in total.
CREATE TABLE fit_download_attempts(
  activity_id TEXT PRIMARY KEY NOT NULL,
  attempts INTEGER NOT NULL,
  last_error TEXT,
  last_at TEXT NOT NULL);

-- History chunks that kept failing with HTTP 5xx. Later runs retry them, at
-- most 3 times in total, instead of letting one bad range stop every sync.
CREATE TABLE backfill_retry(
  endpoint TEXT NOT NULL,
  from_date TEXT NOT NULL,
  to_date TEXT NOT NULL,
  attempts INTEGER NOT NULL,
  last_error TEXT,
  last_at TEXT NOT NULL,
  PRIMARY KEY(endpoint, from_date, to_date));

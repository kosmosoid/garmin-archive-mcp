-- One row per activity whose FIT file was parsed into activity_laps and
-- activity_records: the file (name, size, mtime) and parser version it came
-- from. derive.Rebuild re-parses an activity only when this marker differs.
CREATE TABLE fit_parsed(
  activity_id TEXT PRIMARY KEY NOT NULL,
  file TEXT NOT NULL, size INTEGER NOT NULL, mtime_ns INTEGER NOT NULL,
  parser INTEGER NOT NULL, ok INTEGER NOT NULL);

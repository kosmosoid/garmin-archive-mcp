-- Derived activity tables, rebuilt by derive.Rebuild from the raw archive and
-- the FIT files in fit/. Units: SI (metres, seconds, m/s); *_utc is RFC3339 UTC,
-- *_local is local wall clock time without zone.
CREATE TABLE activities(
  id TEXT PRIMARY KEY NOT NULL,
  name TEXT, type TEXT, sub_type TEXT, event_type TEXT,
  start_utc TEXT, start_local TEXT,
  distance_m REAL, duration_s REAL, moving_s REAL, elapsed_s REAL,
  avg_speed_mps REAL, max_speed_mps REAL,
  avg_hr INTEGER, max_hr INTEGER, avg_cadence REAL, avg_power REAL, norm_power REAL,
  elev_gain_m REAL, elev_loss_m REAL, calories REAL,
  aerobic_te REAL, anaerobic_te REAL, tss REAL, intensity_factor REAL,
  has_fit INTEGER NOT NULL DEFAULT 0, deleted_in_garmin_at TEXT);
CREATE TABLE activity_laps(
  activity_id TEXT NOT NULL, idx INTEGER NOT NULL,
  start_utc TEXT, duration_s REAL, distance_m REAL,
  avg_hr INTEGER, max_hr INTEGER, avg_speed_mps REAL, avg_power INTEGER, avg_cadence INTEGER,
  elev_gain_m INTEGER,
  PRIMARY KEY(activity_id, idx));
CREATE TABLE activity_records(
  activity_id TEXT NOT NULL, ts_utc TEXT NOT NULL,
  lat REAL, lon REAL, alt_m REAL, hr INTEGER, speed_mps REAL, cadence INTEGER, power INTEGER,
  temp_c INTEGER, distance_m REAL,
  PRIMARY KEY(activity_id, ts_utc));

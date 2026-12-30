-- Derived wellness tables. They are rebuilt from the raw archive by derive.Rebuild
-- and never hold data that is not in raw_versions. Units: SI as in the API
-- (metres, seconds, m/s, kg, kcal); *_utc is RFC3339 UTC, *_local is local wall
-- clock time without zone (YYYY-MM-DDTHH:MM:SS).
CREATE TABLE days(
  date TEXT PRIMARY KEY NOT NULL,
  steps INTEGER, distance_m REAL, steps_goal INTEGER, floors REAL,
  total_kcal REAL, active_kcal REAL, bmr_kcal REAL,
  resting_hr INTEGER, min_hr INTEGER, max_hr INTEGER,
  avg_stress INTEGER, max_stress INTEGER,
  bb_min INTEGER, bb_max INTEGER, bb_charged INTEGER, bb_drained INTEGER,
  moderate_min INTEGER, vigorous_min INTEGER, intensity_min INTEGER,
  avg_respiration REAL, avg_spo2 REAL, lowest_spo2 INTEGER);
CREATE TABLE sleep(
  date TEXT PRIMARY KEY NOT NULL,
  start_utc TEXT, end_utc TEXT, start_local TEXT, end_local TEXT,
  total_s INTEGER, deep_s INTEGER, light_s INTEGER, rem_s INTEGER, awake_s INTEGER, nap_s INTEGER,
  score INTEGER, score_qualifier TEXT, feedback TEXT,
  avg_hr REAL, avg_respiration REAL, lowest_respiration REAL, highest_respiration REAL,
  avg_spo2 REAL, lowest_spo2 INTEGER, avg_stress REAL, awake_count INTEGER, need_min INTEGER);
CREATE TABLE hrv(
  date TEXT PRIMARY KEY NOT NULL,
  last_night_avg INTEGER, last_night_5min_high INTEGER, weekly_avg INTEGER,
  baseline_low INTEGER, baseline_high INTEGER, status TEXT);
CREATE TABLE vo2max(
  date TEXT NOT NULL, sport TEXT NOT NULL, value REAL, source_sport TEXT,
  PRIMARY KEY(date, sport));
CREATE TABLE weight(
  ts_utc TEXT PRIMARY KEY NOT NULL,
  date TEXT, kg REAL, bmi REAL, body_fat_pct REAL, muscle_kg REAL, body_water_pct REAL, bone_kg REAL);
CREATE TABLE fitness_age(
  date TEXT PRIMARY KEY NOT NULL,
  fitness_age REAL, chrono_age INTEGER, achievable_fitness_age REAL);
CREATE TABLE series(
  metric TEXT NOT NULL, ts_utc TEXT NOT NULL, value REAL NOT NULL,
  PRIMARY KEY(metric, ts_utc));
CREATE TABLE schema_docs(
  table_name TEXT NOT NULL, column_name TEXT NOT NULL, description TEXT NOT NULL,
  PRIMARY KEY(table_name, column_name));

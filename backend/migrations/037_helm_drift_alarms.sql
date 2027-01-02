-- 037 — alarms on Helm drift.
--
-- Reference DDL. The schema is applied by db.Migrate (AutoMigrate); this file
-- exists because on an on-prem install the database is often owned by a DBA who
-- will not read struct tags and may pre-apply a change under change control.
-- Every statement is idempotent. If this and the Go code disagree, the Go code
-- is what ran.

-- The objects of a release an alarm has nothing new to say about, as a JSON list
-- of names. Null until the release has been compared once, and the first
-- comparison alarms on nothing.
ALTER TABLE helm_drift_releases ADD COLUMN IF NOT EXISTS known text;

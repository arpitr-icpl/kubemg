-- 030 — team groups: a KubeMG group asserted to a cluster as kubemg:g:<name>.
--
-- Reference DDL. The schema is applied by db.Migrate (AutoMigrate); this file
-- exists because on an on-prem install the database is often owned by a DBA who
-- will not read struct tags and may pre-apply a change under change control.
-- Every statement is idempotent. If this and the Go code disagree, the Go code
-- is what ran.

-- The team group names an administrator confirmed the cluster's applied agent
-- package allows, comma-separated. Empty on every existing cluster, so nothing
-- new is asserted until a package is re-applied and the re-apply confirmed.
ALTER TABLE clusters ADD COLUMN IF NOT EXISTS agent_team_groups text;

-- Team groups a call's grant named but KubeMG did not assert, because the
-- cluster's agent was not yet confirmed to allow them. Comma-separated.
ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS withheld_team_groups text;

-- The name a group has on a cluster, kubemg:g:<k8s_name>. The display name in
-- groups.name stays free text. Empty until db.Migrate fills it with the slug of
-- the display name. It leaves a group empty, and logs a warning naming it, when
-- the slug is empty or another group has or also makes it: an empty name is never
-- asserted to a cluster, so the gateway still starts, and an administrator names
-- the group in the console. To choose names ahead of the upgrade, run this file
-- and then
--   UPDATE "groups" SET k8s_name = '<name>' WHERE name = '<group>';
-- with one lowercase DNS label per group.
--
-- k8s_name_locked is set the first time an administrator confirms the name on a
-- cluster, and never cleared: RoleBindings there may be bound to it from then on.
-- Until then the name can be set or changed.
ALTER TABLE "groups" ADD COLUMN IF NOT EXISTS k8s_name varchar(63) NOT NULL DEFAULT '';
ALTER TABLE "groups" ADD COLUMN IF NOT EXISTS k8s_name_locked boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX IF NOT EXISTS idx_groups_k8s_name ON "groups" (k8s_name) WHERE k8s_name <> '';

-- 036 — applications, what they are made of, and who may see them.
--
-- Reference DDL. The schema is applied by db.Migrate (AutoMigrate); this file
-- exists because on an on-prem install the database is often owned by a DBA who
-- will not read struct tags and may pre-apply a change under change control.
-- Every statement is idempotent. If this and the Go code disagree, the Go code
-- is what ran.

CREATE TABLE IF NOT EXISTS applications (
    id          bigserial PRIMARY KEY,
    name        varchar(120) NOT NULL,
    description text,
    created_at  timestamptz,
    updated_at  timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_applications_name ON applications (name);

-- kind is "helm_release" (value is the release's name), "object" (value is
-- Kind.group/name) or "label" (value is key=value). The unique index leaves the
-- application out on purpose: nothing belongs to two of them.
CREATE TABLE IF NOT EXISTS application_targets (
    id             bigserial PRIMARY KEY,
    application_id bigint       NOT NULL,
    cluster_id     bigint       NOT NULL,
    namespace      varchar(63)  NOT NULL,
    kind           varchar(20)  NOT NULL,
    value          varchar(600) NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_application_targets_application_id ON application_targets (application_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_application_target
    ON application_targets (cluster_id, namespace, kind, value);

-- One person or one group per row, never both. level is "logs" or "viewer".
-- This is not a cluster grant: nothing that reads user_cluster_access or
-- group_cluster_access reads this table.
CREATE TABLE IF NOT EXISTS application_access (
    id             bigserial PRIMARY KEY,
    application_id bigint      NOT NULL,
    cluster_id     bigint      NOT NULL,
    user_id        bigint,
    group_id       bigint,
    level          varchar(20) NOT NULL,
    expires_at     timestamptz,
    created_at     timestamptz
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_application_access_user
    ON application_access (application_id, cluster_id, user_id) WHERE user_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_application_access_group
    ON application_access (application_id, cluster_id, group_id) WHERE group_id IS NOT NULL;

-- What a call was let through by when no grant on the cluster covered it. NULL
-- or empty on every other row, and on every row written before this.
ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS application text;
ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS application_level text;

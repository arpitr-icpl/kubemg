-- 036 — what the background check last found about each Helm release.
--
-- Reference DDL. The schema is applied by db.Migrate (AutoMigrate); this file
-- exists because on an on-prem install the database is often owned by a DBA who
-- will not read struct tags and may pre-apply a change under change control.
-- Every statement is idempotent. If this and the Go code disagree, the Go code
-- is what ran.
--
-- Both tables are empty until helm_drift_check_hours is set. They hold counts
-- and object names, never a field or a value. An older server ignores them, and
-- dropping them loses only results the next check writes again.

CREATE TABLE IF NOT EXISTS helm_drift_clusters (
    cluster_id   bigint PRIMARY KEY,
    attempted_at timestamptz NOT NULL,
    checked_at   timestamptz,
    message      text
);

CREATE TABLE IF NOT EXISTS helm_drift_releases (
    id                bigserial PRIMARY KEY,
    cluster_id        bigint       NOT NULL,
    namespace         varchar(190) NOT NULL,
    name              varchar(190) NOT NULL,
    chart_name        varchar(190),
    chart_version     varchar(190),
    revision          bigint       NOT NULL,
    compared_revision bigint       NOT NULL,
    status            varchar(16)  NOT NULL,
    reason            text,
    objects           bigint       NOT NULL,
    unknown           bigint       NOT NULL,
    changed_fields    bigint       NOT NULL,
    missing_fields    bigint       NOT NULL,
    extra_fields      bigint       NOT NULL,
    drifted           text
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_helm_drift_release
    ON helm_drift_releases (cluster_id, namespace, name);

-- 039 — federated sign-ins waiting on an identity provider.
--
-- Reference DDL. The schema is applied by db.Migrate (AutoMigrate); this file is
-- the record of it. Every statement is idempotent.
--
-- Used only when several replicas run with KUBEMG_PEER_LISTEN_ADDR set: the
-- provider may send the browser back to another replica than the one it left. A
-- single replica keeps these in memory and leaves the table empty. A row lives
-- ten minutes at most, and its payload is sealed like every other credential.

CREATE TABLE IF NOT EXISTS sso_flows (
    state_hash VARCHAR(64) PRIMARY KEY,
    source     VARCHAR(64) NOT NULL,
    payload    TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_sso_flows_source ON sso_flows (source, created_at);
CREATE INDEX IF NOT EXISTS idx_sso_flows_created_at ON sso_flows (created_at);
CREATE INDEX IF NOT EXISTS idx_sso_flows_expires_at ON sso_flows (expires_at);

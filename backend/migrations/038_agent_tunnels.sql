-- 038 — which replica holds which cluster's agent tunnel.
--
-- Reference DDL. The schema is applied by db.Migrate (AutoMigrate); this file is
-- the record of it. Every statement is idempotent.
--
-- Used only when several replicas run with KUBEMG_PEER_LISTEN_ADDR set; a single
-- replica leaves both tables empty. Both are operational state, not history, and
-- hold no credential. Emptied, they fill themselves again within seconds.

CREATE TABLE IF NOT EXISTS replicas (
    id         VARCHAR(64) PRIMARY KEY,
    address    VARCHAR(255) NOT NULL,
    version    VARCHAR(64),
    started_at TIMESTAMPTZ  NOT NULL,
    seen_at    TIMESTAMPTZ  NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_tunnels (
    cluster_id    BIGINT PRIMARY KEY,
    tunnel_id     VARCHAR(64) NOT NULL,
    replica_id    VARCHAR(64) NOT NULL,
    agent_version VARCHAR(64),
    source_addr   VARCHAR(64),
    claimed_at    TIMESTAMPTZ NOT NULL,
    leaving       BOOLEAN     NOT NULL DEFAULT false,
    released_at   TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_agent_tunnels_replica_id ON agent_tunnels (replica_id);

package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

/*
 * The tunnel directory: which replica holds which cluster's agent.
 *
 * An agent's tunnel is a socket in one process's memory. With several replicas a
 * call can reach any of them, so each has to be able to find out who holds the
 * socket. These two tables are that answer; pkg/bastion's Directory is their
 * only user, and nothing reads or writes them in a single-replica install.
 *
 * Two rules carry the correctness:
 *
 *   - **Every time is the database's.** Replicas compare how old things are, and
 *     their own clocks need not agree.
 *   - **Every write takes the cluster's row first.** Claiming a tunnel, releasing
 *     it and rotating the cluster's token each move the cluster's health and its
 *     directory row together, in that order, so they queue up behind one another
 *     instead of interleaving. An old replica finishing late therefore cannot
 *     mark a cluster offline after its agent came back somewhere else.
 *
 * A released row is kept, with the moment it was released, rather than deleted:
 * "its agent left a second ago" is what tells a caller to wait for it.
 */

// ErrTunnelSuperseded means a newer connection holds the cluster, so the one
// being claimed must close.
var ErrTunnelSuperseded = errors.New("a newer agent tunnel holds this cluster")

// Replica is one running server process.
type Replica struct {
	ID string `gorm:"primaryKey;size:64"`
	// Address is where the other replicas reach this one, host:port.
	Address   string    `gorm:"size:255;not null"`
	Version   string    `gorm:"size:64"`
	StartedAt time.Time `gorm:"not null"`
	// SeenAt is renewed every few seconds for as long as the process can reach
	// the database.
	SeenAt time.Time `gorm:"not null"`
}

// TableName pins the table name.
func (Replica) TableName() string { return "replicas" }

// AgentTunnel is where a cluster's agent is attached, or last was.
type AgentTunnel struct {
	ClusterID uint `gorm:"primaryKey;autoIncrement:false"`
	// TunnelID names one connection, so a replica can tell its own tunnel from
	// the one that replaced it.
	TunnelID     string `gorm:"size:64;not null"`
	ReplicaID    string `gorm:"size:64;not null;index"`
	AgentVersion string `gorm:"size:64"`
	SourceAddr   string `gorm:"size:64"`
	// ClaimedAt is when the agent connected. The newest connection wins.
	ClaimedAt time.Time `gorm:"not null"`
	// Leaving is set while the replica holding it is stopping, so the connection
	// that replaces it is known for a move and not recorded as a takeover.
	Leaving bool `gorm:"not null;default:false"`
	// ReleasedAt is set once the agent has gone.
	ReleasedAt *time.Time
}

// TableName pins the table name.
func (AgentTunnel) TableName() string { return "agent_tunnels" }

// TunnelClaim is an agent connection taking its cluster.
type TunnelClaim struct {
	Tunnel AgentTunnel
	// Credential is the registration token the agent connected with. A claim
	// whose token is no longer the cluster's is refused.
	Credential string
	// Age is how long ago the agent connected, asked for at the last moment.
	Age func() time.Duration
	// State is written to the cluster with the claim. Nil leaves it alone.
	State *AgentState
}

// databaseNow reads the database's clock inside a transaction.
func databaseNow(tx *gorm.DB) (time.Time, error) {
	var now time.Time
	err := tx.Raw(`SELECT clock_timestamp()`).Row().Scan(&now)
	return now.UTC(), err
}

// lockCluster takes the cluster's row, which is what orders every writer of its
// tunnel. It reads only the columns it needs: the row also carries credentials.
func lockCluster(tx *gorm.DB, id uint) (Cluster, error) {
	var cluster Cluster
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id", "connection_mode", "agent_token_hash").
		Where("id = ?", id).First(&cluster).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return cluster, ErrNotFound
	}
	return cluster, err
}

// ClaimAgentTunnel records that an agent is attached to a replica, and returns
// the live connection it replaced, if there was one.
//
// It answers ErrTunnelSuperseded when a newer connection already holds the
// cluster, and ErrNotFound when the cluster is gone or its token has changed.
// Claiming a tunnel already held is a no-op, so a claim can be repeated until it
// lands.
func (s *Store) ClaimAgentTunnel(ctx context.Context, claim TunnelClaim) (*AgentTunnel, error) {
	var replaced *AgentTunnel
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		replaced = nil
		cluster, err := lockCluster(tx, claim.Tunnel.ClusterID)
		if err != nil {
			return err
		}
		if cluster.ConnectionMode != ModeAgent || claim.Credential == "" ||
			cluster.AgentTokenHash != HashAgentToken(claim.Credential) {
			return ErrNotFound
		}
		now, err := databaseNow(tx)
		if err != nil {
			return err
		}
		next := claim.Tunnel
		next.ClaimedAt = now.Add(-claim.Age())
		next.ReleasedAt = nil

		var held []AgentTunnel
		if err := tx.Where("cluster_id = ?", next.ClusterID).Limit(1).Find(&held).Error; err != nil {
			return err
		}
		if len(held) == 1 && held[0].ReleasedAt == nil && held[0].TunnelID != next.TunnelID {
			if held[0].ClaimedAt.After(next.ClaimedAt) {
				return ErrTunnelSuperseded
			}
			replaced = &held[0]
		}
		if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&next).Error; err != nil {
			return err
		}
		if claim.State == nil {
			return nil
		}
		return updateClusterAgent(tx, next.ClusterID, *claim.State)
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrTunnelSuperseded) {
			return nil, err
		}
		return nil, fmt.Errorf("claim agent tunnel: %w", err)
	}
	return replaced, nil
}

// ReleaseAgentTunnel records that a tunnel is gone, and with it the cluster's
// health. It reports false, and changes nothing, when the cluster is no longer
// held by that tunnel: its agent is attached somewhere else by now.
func (s *Store) ReleaseAgentTunnel(
	ctx context.Context, clusterID uint, tunnelID string, state AgentState,
) (bool, error) {
	released := false
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		released = false
		if _, err := lockCluster(tx, clusterID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		res := tx.Model(&AgentTunnel{}).
			Where("cluster_id = ? AND tunnel_id = ? AND released_at IS NULL", clusterID, tunnelID).
			Update("released_at", gorm.Expr("clock_timestamp()"))
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		released = true
		if err := updateClusterAgent(tx, clusterID, state); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("release agent tunnel: %w", err)
	}
	return released, nil
}

// MarkAgentTunnelsLeaving says that a replica is about to close its tunnels.
func (s *Store) MarkAgentTunnelsLeaving(ctx context.Context, replicaID string) error {
	err := s.gdb.WithContext(ctx).Model(&AgentTunnel{}).
		Where("replica_id = ? AND released_at IS NULL", replicaID).
		Update("leaving", true).Error
	if err != nil {
		return fmt.Errorf("mark agent tunnels leaving: %w", err)
	}
	return nil
}

// TunnelLocation is one row of the directory as a replica uses it.
type TunnelLocation struct {
	AgentTunnel
	// Address is the holding replica's, empty once that replica is forgotten.
	Address string
	// GoneFor is how long ago the agent left. Zero while it is attached.
	GoneFor time.Duration
}

// AgentTunnels reads the whole directory: one row per agent-mode cluster that
// has connected since the directory was switched on.
func (s *Store) AgentTunnels(ctx context.Context) ([]TunnelLocation, error) {
	var rows []struct {
		AgentTunnel
		Address     string
		GoneSeconds float64
	}
	err := s.gdb.WithContext(ctx).Raw(`
		SELECT t.*, COALESCE(r.address, '') AS address,
		       COALESCE(EXTRACT(EPOCH FROM clock_timestamp() - t.released_at), 0)::float8 AS gone_seconds
		FROM agent_tunnels t LEFT JOIN replicas r ON r.id = t.replica_id`).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("agent tunnels: %w", err)
	}
	out := make([]TunnelLocation, len(rows))
	for i, row := range rows {
		out[i] = TunnelLocation{
			AgentTunnel: row.AgentTunnel,
			Address:     row.Address,
			GoneFor:     time.Duration(row.GoneSeconds * float64(time.Second)),
		}
	}
	return out, nil
}

// BeatReplica renews a replica's row, writing it first if it is not there: the
// others may have removed it while this process could not reach the database.
func (s *Store) BeatReplica(ctx context.Context, replica Replica) error {
	err := s.gdb.WithContext(ctx).Exec(`
		INSERT INTO replicas (id, address, version, started_at, seen_at)
		VALUES (?, ?, ?, clock_timestamp(), clock_timestamp())
		ON CONFLICT (id) DO UPDATE SET seen_at = clock_timestamp(), address = excluded.address`,
		replica.ID, replica.Address, replica.Version).Error
	if err != nil {
		return fmt.Errorf("replica heartbeat: %w", err)
	}
	return nil
}

// SilentReplicas are the ones that have not renewed their row for that long.
func (s *Store) SilentReplicas(ctx context.Context, silence time.Duration) ([]Replica, error) {
	var out []Replica
	err := s.gdb.WithContext(ctx).
		Where("seen_at < clock_timestamp() - ? * interval '1 second'", silence.Seconds()).
		Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("silent replicas: %w", err)
	}
	return out, nil
}

// OtherReplicas is every replica but one.
func (s *Store) OtherReplicas(ctx context.Context, id string) ([]Replica, error) {
	var out []Replica
	if err := s.gdb.WithContext(ctx).Where("id <> ?", id).Order("id").Find(&out).Error; err != nil {
		return nil, fmt.Errorf("replicas: %w", err)
	}
	return out, nil
}

// ForgetReplica removes a replica's row, unless a tunnel is still recorded as
// held by it. Release those first.
func (s *Store) ForgetReplica(ctx context.Context, id string) error {
	err := s.gdb.WithContext(ctx).Exec(`
		DELETE FROM replicas WHERE id = ? AND NOT EXISTS (
			SELECT 1 FROM agent_tunnels WHERE replica_id = replicas.id AND released_at IS NULL)`, id).Error
	if err != nil {
		return fmt.Errorf("forget replica: %w", err)
	}
	return nil
}

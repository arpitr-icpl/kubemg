package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
)

func agentCluster(t *testing.T, gdb *gorm.DB, token string) *Cluster {
	t.Helper()
	cluster := &Cluster{
		Name: "c-" + token, ConnectionMode: ModeAgent, Status: StatusPending,
		AgentToken: token, AgentTokenHash: HashAgentToken(token),
	}
	if err := gdb.Create(cluster).Error; err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	return cluster
}

func claimOf(cluster *Cluster, token, replica, tunnel string, age time.Duration) TunnelClaim {
	return TunnelClaim{
		Tunnel:     AgentTunnel{ClusterID: cluster.ID, TunnelID: tunnel, ReplicaID: replica, SourceAddr: "192.0.2.1"},
		Credential: token,
		Age:        func() time.Duration { return age },
		State:      &AgentState{Connected: true, AgentVersion: "1", At: time.Now()},
	}
}

func statusOf(t *testing.T, store *Store, id uint) string {
	t.Helper()
	cluster, err := store.ClusterByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return cluster.Status
}

func TestTheNewestAgentConnectionHoldsTheCluster(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	cluster := agentCluster(t, gdb, "tok")
	down := AgentState{StatusMessage: "gone", At: time.Now()}

	if previous, err := store.ClaimAgentTunnel(ctx, claimOf(cluster, "tok", "a", "t1", time.Minute)); err != nil || previous != nil {
		t.Fatalf("first claim: %v, %v", previous, err)
	}
	// Repeating it changes nothing.
	if previous, err := store.ClaimAgentTunnel(ctx, claimOf(cluster, "tok", "a", "t1", time.Minute)); err != nil || previous != nil {
		t.Fatalf("repeated claim: %v, %v", previous, err)
	}
	previous, err := store.ClaimAgentTunnel(ctx, claimOf(cluster, "tok", "b", "t2", 0))
	if err != nil || previous == nil || previous.TunnelID != "t1" || previous.SourceAddr != "192.0.2.1" {
		t.Fatalf("second claim: %+v, %v", previous, err)
	}
	// The older one comes back late: it must not take the cluster again, nor mark
	// it offline.
	if _, err := store.ClaimAgentTunnel(ctx, claimOf(cluster, "tok", "a", "t1", time.Minute)); !errors.Is(err, ErrTunnelSuperseded) {
		t.Fatalf("late claim: %v", err)
	}
	if released, err := store.ReleaseAgentTunnel(ctx, cluster.ID, "t1", down); err != nil || released {
		t.Fatalf("late release: %v, %v", released, err)
	}
	if got := statusOf(t, store, cluster.ID); got != StatusHealthy {
		t.Fatalf("status after the late release = %s", got)
	}
	if released, err := store.ReleaseAgentTunnel(ctx, cluster.ID, "t2", down); err != nil || !released {
		t.Fatalf("release: %v, %v", released, err)
	}
	if got := statusOf(t, store, cluster.ID); got != StatusUnhealthy {
		t.Fatalf("status after the release = %s", got)
	}
	rows, err := store.AgentTunnels(ctx)
	if err != nil || len(rows) != 1 || rows[0].ReleasedAt == nil || rows[0].GoneFor <= 0 || rows[0].GoneFor > time.Minute {
		t.Fatalf("directory = %+v, %v", rows, err)
	}
	// Released by mistake (a replica taken for dead), an old tunnel takes it back.
	if _, err := store.ClaimAgentTunnel(ctx, claimOf(cluster, "tok", "b", "t2", time.Hour)); err != nil {
		t.Fatalf("claim of a released cluster: %v", err)
	}
}

func TestARotatedTokenCannotHoldTheCluster(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	cluster := agentCluster(t, gdb, "old")
	if _, err := store.ClaimAgentTunnel(ctx, claimOf(cluster, "old", "a", "t1", 0)); err != nil {
		t.Fatal(err)
	}
	if err := store.RotateClusterAgentToken(ctx, cluster.ID, "new"); err != nil {
		t.Fatal(err)
	}
	rows, _ := store.AgentTunnels(ctx)
	if len(rows) != 1 || rows[0].ReleasedAt == nil {
		t.Fatalf("the rotation left the old tunnel in the directory: %+v", rows)
	}
	if _, err := store.ClaimAgentTunnel(ctx, claimOf(cluster, "old", "a", "t1", 0)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("claim with the old token: %v", err)
	}
}

func TestAReplicaIsForgottenOnlyWithoutTunnels(t *testing.T) {
	store, gdb := postgresStore(t)
	ctx := context.Background()
	cluster := agentCluster(t, gdb, "tok")
	if err := store.BeatReplica(ctx, Replica{ID: "a", Address: "192.0.2.9:8445"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimAgentTunnel(ctx, claimOf(cluster, "tok", "a", "t1", 0)); err != nil {
		t.Fatal(err)
	}
	if silent, err := store.SilentReplicas(ctx, time.Minute); err != nil || len(silent) != 0 {
		t.Fatalf("silent = %v, %v", silent, err)
	}
	if err := gdb.Exec(`UPDATE replicas SET seen_at = clock_timestamp() - interval '2 minutes'`).Error; err != nil {
		t.Fatal(err)
	}
	if silent, err := store.SilentReplicas(ctx, time.Minute); err != nil || len(silent) != 1 {
		t.Fatalf("silent = %v, %v", silent, err)
	}
	if err := store.ForgetReplica(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if others, _ := store.OtherReplicas(ctx, "b"); len(others) != 1 {
		t.Fatal("a replica still holding a tunnel was forgotten")
	}
	if rows, _ := store.AgentTunnels(ctx); rows[0].Address != "192.0.2.9:8445" {
		t.Fatalf("address = %q", rows[0].Address)
	}
	if _, err := store.ReleaseAgentTunnel(ctx, cluster.ID, "t1", AgentState{At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := store.ForgetReplica(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if others, _ := store.OtherReplicas(ctx, "b"); len(others) != 0 {
		t.Fatal("the replica is still listed")
	}
}

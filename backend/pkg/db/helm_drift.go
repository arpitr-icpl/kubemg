package db

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

/*
 * What the background drift check last found, one row per Helm release.
 *
 * It keeps counts and the names of objects, and nothing else: no field, no
 * value, no manifest. Those are read live, as the person looking, when they open
 * a release. A pass replaces a cluster's rows whole; a failed one leaves them and
 * says so on the cluster's row, which is what keeps an old answer from being
 * shown as a current one.
 */

// HelmDriftCluster is when and how one cluster was last checked.
type HelmDriftCluster struct {
	ClusterID uint `gorm:"primaryKey;autoIncrement:false" json:"cluster_id"`
	// AttemptedAt is the last try, CheckedAt the last one that finished.
	AttemptedAt time.Time  `gorm:"not null" json:"attempted_at"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
	// Message is why the last try failed. Empty when it finished.
	Message string `gorm:"type:text" json:"message,omitempty"`
}

// TableName pins the table name.
func (HelmDriftCluster) TableName() string { return "helm_drift_clusters" }

// HelmDriftRelease is one release as of its cluster's last finished check.
type HelmDriftRelease struct {
	ID        uint   `gorm:"primaryKey" json:"-"`
	ClusterID uint   `gorm:"uniqueIndex:idx_helm_drift_release;not null" json:"cluster_id"`
	Namespace string `gorm:"size:190;uniqueIndex:idx_helm_drift_release;not null" json:"namespace"`
	Name      string `gorm:"size:190;uniqueIndex:idx_helm_drift_release;not null" json:"name"`

	ChartName    string `gorm:"size:190" json:"chart_name"`
	ChartVersion string `gorm:"size:190" json:"chart_version"`
	Revision     int    `gorm:"not null" json:"revision"`
	// ComparedRevision is the last revision that succeeded; zero for none.
	ComparedRevision int `gorm:"not null" json:"compared_revision"`

	// Status is in_sync, extra, drifted or unknown.
	Status string `gorm:"size:16;not null" json:"status"`
	// Reason is why a release is unknown.
	Reason string `gorm:"type:text" json:"reason,omitempty"`

	Objects       int `gorm:"not null" json:"objects"`
	Unknown       int `gorm:"not null" json:"unknown"`
	ChangedFields int `gorm:"not null" json:"changed_fields"`
	MissingFields int `gorm:"not null" json:"missing_fields"`
	ExtraFields   int `gorm:"not null" json:"extra_fields"`
	// Drifted names the objects that differ or are gone.
	Drifted []string `gorm:"serializer:json;type:text" json:"drifted"`

	// Known names the objects an alarm has nothing new to say about: those that
	// differ, and those that could not be read and were known, or never read,
	// before. Null until the release has been compared once.
	Known []string `gorm:"serializer:json;type:text" json:"-"`
	// Unread names the objects this check could not read.
	Unread []string `gorm:"-" json:"-"`
}

// TableName pins the table name.
func (HelmDriftRelease) TableName() string { return "helm_drift_releases" }

// ReplaceHelmDrift writes one finished check of a cluster. ErrNotFound means the
// cluster was removed while it was being read.
func (s *Store) ReplaceHelmDrift(ctx context.Context, clusterID uint, at time.Time, releases []HelmDriftRelease) error {
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row := HelmDriftCluster{ClusterID: clusterID, AttemptedAt: at, CheckedAt: &at}
		if err := putHelmDriftCluster(tx, row, "attempted_at", "checked_at", "message"); err != nil {
			return err
		}
		if err := tx.Where("cluster_id = ?", clusterID).Delete(&HelmDriftRelease{}).Error; err != nil {
			return err
		}
		if len(releases) == 0 {
			return nil
		}
		rows := make([]HelmDriftRelease, len(releases))
		for i, release := range releases {
			release.ID, release.ClusterID = 0, clusterID
			rows[i] = release
		}
		return tx.CreateInBatches(rows, 200).Error
	})
	if err != nil {
		return fmt.Errorf("replace helm drift: %w", err)
	}
	return nil
}

// RecordHelmDriftFailure says a check failed, leaving what the last finished one
// wrote.
func (s *Store) RecordHelmDriftFailure(ctx context.Context, clusterID uint, at time.Time, message string) error {
	row := HelmDriftCluster{ClusterID: clusterID, AttemptedAt: at, Message: message}
	if err := putHelmDriftCluster(s.gdb.WithContext(ctx), row, "attempted_at", "message"); err != nil {
		return fmt.Errorf("record helm drift failure: %w", err)
	}
	return nil
}

func putHelmDriftCluster(tx *gorm.DB, row HelmDriftCluster, columns ...string) error {
	var known int64
	if err := tx.Model(&Cluster{}).Where("id = ?", row.ClusterID).Count(&known).Error; err != nil {
		return err
	}
	if known == 0 {
		return ErrNotFound
	}
	return tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "cluster_id"}},
		DoUpdates: clause.AssignmentColumns(columns),
	}).Create(&row).Error
}

// HelmDriftClusters returns every cluster ever checked.
func (s *Store) HelmDriftClusters(ctx context.Context) ([]HelmDriftCluster, error) {
	rows := []HelmDriftCluster{}
	if err := s.gdb.WithContext(ctx).Order("cluster_id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("helm drift clusters: %w", err)
	}
	return rows, nil
}

// HelmDriftReleases returns the named clusters' releases.
func (s *Store) HelmDriftReleases(ctx context.Context, clusterIDs []uint) ([]HelmDriftRelease, error) {
	rows := []HelmDriftRelease{}
	if len(clusterIDs) == 0 {
		return rows, nil
	}
	err := s.gdb.WithContext(ctx).Where("cluster_id IN ?", clusterIDs).
		Order("cluster_id, namespace, name").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("helm drift releases: %w", err)
	}
	return rows, nil
}

// deleteClusterHelmDrift removes a cluster's results with the cluster.
func deleteClusterHelmDrift(tx *gorm.DB, clusterID uint) error {
	if err := tx.Where("cluster_id = ?", clusterID).Delete(&HelmDriftRelease{}).Error; err != nil {
		return fmt.Errorf("delete helm drift releases: %w", err)
	}
	if err := tx.Where("cluster_id = ?", clusterID).Delete(&HelmDriftCluster{}).Error; err != nil {
		return fmt.Errorf("delete helm drift cluster: %w", err)
	}
	return nil
}

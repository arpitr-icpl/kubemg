package db

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SSOFlow is a federated sign-in waiting for its identity provider to send the
// browser back. It is a row only where several replicas run, because the browser
// may come back to another one; a single replica keeps its flows in memory.
//
// Only the hash of the state is kept, and the payload, which holds the PKCE
// verifier, is sealed.
type SSOFlow struct {
	StateHash string    `gorm:"primaryKey;size:64"`
	Source    string    `gorm:"size:64;not null;index:idx_sso_flows_source,priority:1"`
	Payload   string    `gorm:"type:text;not null;serializer:secret" json:"-"`
	CreatedAt time.Time `gorm:"not null;index:idx_sso_flows_source,priority:2;index:idx_sso_flows_created_at"`
	ExpiresAt time.Time `gorm:"not null;index"`
}

// TableName pins the table name.
func (SSOFlow) TableName() string { return "sso_flows" }

// PutSSOFlow files a flow. Expired flows go first; then, past perSource flows
// from one address or total in all, the oldest make room. Starting a sign-in
// needs no session, so the table has to be bounded, and dropping the oldest
// rather than refusing the newest is what keeps one address from locking others
// out. Two calls at once may overshoot a bound by one, which the next corrects.
func (s *Store) PutSSOFlow(ctx context.Context, flow *SSOFlow, perSource, total int) error {
	now := time.Now().UTC()
	flow.CreatedAt, flow.ExpiresAt = now, flow.ExpiresAt.UTC()
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("expires_at < ?", now).Delete(&SSOFlow{}).Error; err != nil {
			return err
		}
		if err := tx.Create(flow).Error; err != nil {
			return err
		}
		for _, old := range []*gorm.DB{
			tx.Model(&SSOFlow{}).Select("state_hash").Where("source = ?", flow.Source).
				Order("created_at DESC").Offset(perSource),
			tx.Model(&SSOFlow{}).Select("state_hash").Order("created_at DESC").Offset(total),
		} {
			if err := tx.Where("state_hash IN (?)", old).Delete(&SSOFlow{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("store sign-in: %w", err)
	}
	return nil
}

// TakeSSOFlow returns a flow and removes it in one statement, so of two
// callbacks with one state, on any replicas, exactly one finds it. Gone, expired
// or already taken is nil.
func (s *Store) TakeSSOFlow(ctx context.Context, stateHash string) (*SSOFlow, error) {
	var rows []SSOFlow
	err := s.gdb.WithContext(ctx).
		Clauses(clause.Returning{}).
		Where("state_hash = ? AND expires_at > ?", stateHash, time.Now().UTC()).
		Delete(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("redeem sign-in: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
}

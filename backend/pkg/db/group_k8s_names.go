package db

import (
	"fmt"
	"slices"
	"strings"

	"gorm.io/gorm"
)

// backfillGroupK8sNames gives every group that predates Kubernetes names the
// slug of its display name, and returns a warning for each group it left
// without one.
//
// It never refuses to start the gateway and never picks between groups. A group
// whose display name makes no usable slug (`開発`, `Разработка`), or whose slug
// another group has or also makes, is left with an empty name, which is never
// asserted to a cluster or written into an agent package, so leaving it is safe.
// Every group that shares a colliding slug is left empty, not just the later
// ones: giving it to the lowest id would be choosing for the administrator, and
// the name lands in RBAC on the clusters. An administrator names those groups
// from the console, until the name is first confirmed on a cluster.
//
// It also records the lock on every group whose name a cluster already confirmed
// before the lock existed, so the rule holds for installs that upgrade.
func backfillGroupK8sNames(gdb *gorm.DB) ([]string, error) {
	var warnings []string
	err := gdb.Transaction(func(tx *gorm.DB) error {
		var groups []Group
		if err := tx.Select("id", "name", "k8s_name").Order("id asc").Find(&groups).Error; err != nil {
			return fmt.Errorf("read groups: %w", err)
		}
		taken := map[string]bool{}
		for _, g := range groups {
			if g.K8sName != "" {
				taken[g.K8sName] = true
			}
		}
		wanting := map[string][]Group{}
		for _, g := range groups {
			if g.K8sName != "" {
				continue
			}
			slug := TeamGroupSlug(g.Name)
			if !ValidTeamGroupName(slug) {
				warnings = append(warnings, fmt.Sprintf(
					"group %q has no Kubernetes name: its display name makes no usable one (%q)", g.Name, slug))
				continue
			}
			wanting[slug] = append(wanting[slug], g)
		}
		slugs := make([]string, 0, len(wanting))
		for slug := range wanting {
			slugs = append(slugs, slug)
		}
		slices.Sort(slugs)
		for _, slug := range slugs {
			sharing := wanting[slug]
			if taken[slug] || len(sharing) > 1 {
				names := make([]string, 0, len(sharing))
				for _, g := range sharing {
					names = append(names, fmt.Sprintf("%q", g.Name))
				}
				warnings = append(warnings, fmt.Sprintf(
					"no Kubernetes name set for %s: the name %q is already taken or made by more than one group",
					strings.Join(names, ", "), slug))
				continue
			}
			if err := tx.Model(&Group{}).Where("id = ?", sharing[0].ID).Update("k8s_name", slug).Error; err != nil {
				return fmt.Errorf("set a group's Kubernetes name: %w", err)
			}
		}
		return lockConfirmedGroupNames(tx)
	})
	return warnings, err
}

// lockConfirmedGroupNames sets the lock on every group whose name is confirmed
// on some cluster right now. It only ever sets it.
func lockConfirmedGroupNames(tx *gorm.DB) error {
	var lists []string
	if err := tx.Model(&Cluster{}).Where("agent_team_groups <> ''").Pluck("agent_team_groups", &lists).Error; err != nil {
		return fmt.Errorf("read confirmed team groups: %w", err)
	}
	var confirmed []string
	for _, list := range lists {
		confirmed = append(confirmed, splitNamespaces(list)...)
	}
	if len(confirmed) == 0 {
		return nil
	}
	return lockGroupNames(tx, confirmed)
}

// lockGroupNames records that these names have been confirmed on a cluster.
func lockGroupNames(tx *gorm.DB, names []string) error {
	if len(names) == 0 {
		return nil
	}
	if err := tx.Model(&Group{}).Where("k8s_name IN ? AND k8s_name_locked = ?", names, false).
		Update("k8s_name_locked", true).Error; err != nil {
		return fmt.Errorf("lock group names: %w", err)
	}
	return nil
}

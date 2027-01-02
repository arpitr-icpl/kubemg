package db

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"k8s.io/apimachinery/pkg/util/validation"
)

/*
 * An application is a Helm release, one object and what it owns, or whatever
 * carries a label, inside a namespace it may share with others. Kubernetes RBAC cannot select by owner, so
 * access to one is KubeMG's own decision and never the cluster's.
 *
 * That is why it is kept apart from every other grant: AccessForUser does not
 * read these tables and must not start to. Whoever holds only application access
 * has no grant on the cluster, so every route refuses them until one asks for
 * application access by name.
 */

// What an application target names.
const (
	// TargetHelmRelease is everything a Helm release made, by the release's name.
	TargetHelmRelease = "helm_release"
	// TargetObject is one object and everything it controls, as Kind.group/name.
	// A core kind has no group: Service/name.
	TargetObject = "object"
	// TargetLabel is every object in the namespace that carries one label, as
	// key=value, and what those control. Only the object at the top is looked at.
	// It gives way to anything else that owns the object: see AddRivals.
	TargetLabel = "label"
)

// What access to an application allows.
const (
	// ApplicationLevelLogs lists the application's pods and reads their logs.
	ApplicationLevelLogs = "logs"
	// ApplicationLevelViewer also reads its workloads, with values masked.
	ApplicationLevelViewer = "viewer"
)

// ValidApplicationLevel reports whether a level is one KubeMG knows.
func ValidApplicationLevel(level string) bool {
	return level == ApplicationLevelLogs || level == ApplicationLevelViewer
}

// Application is a named set of targets access can be given to.
type Application struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	Name        string    `gorm:"size:120;uniqueIndex;not null" json:"name"`
	Description string    `gorm:"type:text" json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`

	// Targets and AccessCount are filled by the reads that list applications.
	Targets     []ApplicationTarget `gorm:"-" json:"-"`
	AccessCount int64               `gorm:"-" json:"-"`
}

// TableName pins the table name.
func (Application) TableName() string { return "applications" }

// ApplicationTarget is one thing an application is made of, on one cluster. The
// uniqueness leaves the application out: nothing belongs to two of them.
type ApplicationTarget struct {
	ID            uint   `gorm:"primaryKey" json:"id"`
	ApplicationID uint   `gorm:"index;not null" json:"application_id"`
	ClusterID     uint   `gorm:"uniqueIndex:idx_application_target,priority:1;not null" json:"cluster_id"`
	Namespace     string `gorm:"size:63;uniqueIndex:idx_application_target,priority:2;not null" json:"namespace"`
	Kind          string `gorm:"size:20;uniqueIndex:idx_application_target,priority:3;not null" json:"kind"`
	Value         string `gorm:"size:600;uniqueIndex:idx_application_target,priority:4;not null" json:"value"`
}

// TableName pins the table name.
func (ApplicationTarget) TableName() string { return "application_targets" }

// Same reports whether two targets name the same thing, whoever owns it.
func (t ApplicationTarget) Same(other ApplicationTarget) bool {
	return t.ClusterID == other.ClusterID && t.Namespace == other.Namespace &&
		t.Kind == other.Kind && t.Value == other.Value
}

// ObjectTarget writes an object the way a target's value does.
func ObjectTarget(kind, group, name string) string {
	if group != "" {
		kind += "." + group
	}
	return kind + "/" + name
}

var (
	// Helm's own rule for a release name.
	targetRelease = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	targetKind    = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}$`)
	targetGroup   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	// An object's name is as wide as a path segment may be: some kinds allow a
	// colon or a capital letter.
	targetName = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.:]*[A-Za-z0-9])?$`)
)

// Check says what is wrong with a target, or nil.
func (t ApplicationTarget) Check() error {
	if t.ClusterID == 0 {
		return errors.New("a target needs a cluster")
	}
	if !IsNamespaceName(t.Namespace) {
		return fmt.Errorf("%q is not a valid namespace name", t.Namespace)
	}
	switch t.Kind {
	case TargetHelmRelease:
		if len(t.Value) > 53 || !targetRelease.MatchString(t.Value) {
			return fmt.Errorf("%q is not a valid Helm release name", t.Value)
		}
	case TargetObject:
		address, name, ok := strings.Cut(t.Value, "/")
		kind, group, grouped := strings.Cut(address, ".")
		if !ok || !targetKind.MatchString(kind) || len(name) > 253 || !targetName.MatchString(name) ||
			(grouped && (len(group) > 253 || !targetGroup.MatchString(group))) {
			return fmt.Errorf("%q is not an object: write it as Kind.group/name", t.Value)
		}
	case TargetLabel:
		// Kubernetes' own rules for both halves. An empty value is allowed there
		// and refused here: it would match every label somebody left unfinished.
		key, value, ok := strings.Cut(t.Value, "=")
		if !ok || value == "" || len(validation.IsQualifiedName(key)) > 0 || len(validation.IsValidLabelValue(value)) > 0 {
			return fmt.Errorf("%q is not a label: write it as key=value, with no wildcard", t.Value)
		}
	default:
		return fmt.Errorf("%q is not a target kind: use %s, %s or %s", t.Kind, TargetHelmRelease, TargetObject, TargetLabel)
	}
	return nil
}

// ApplicationAccess gives one person or one group a level on an application, on
// one cluster. Exactly one of UserID and GroupID is set.
type ApplicationAccess struct {
	ID            uint  `gorm:"primaryKey" json:"id"`
	ApplicationID uint  `gorm:"uniqueIndex:idx_application_access_user,priority:1,where:user_id IS NOT NULL;uniqueIndex:idx_application_access_group,priority:1,where:group_id IS NOT NULL;not null" json:"application_id"`
	ClusterID     uint  `gorm:"uniqueIndex:idx_application_access_user,priority:2,where:user_id IS NOT NULL;uniqueIndex:idx_application_access_group,priority:2,where:group_id IS NOT NULL;not null" json:"cluster_id"`
	UserID        *uint `gorm:"uniqueIndex:idx_application_access_user,priority:3,where:user_id IS NOT NULL" json:"user_id"`
	GroupID       *uint `gorm:"uniqueIndex:idx_application_access_group,priority:3,where:group_id IS NOT NULL" json:"group_id"`

	Level string `gorm:"size:20;not null" json:"level"`
	// ExpiresAt is when this stops counting. As with a cluster grant, the reader
	// enforces it, not a sweeper.
	ExpiresAt *time.Time `json:"expires_at"`
	CreatedAt time.Time  `json:"created_at"`
}

// TableName pins the table name.
func (ApplicationAccess) TableName() string { return "application_access" }

func (a ApplicationAccess) live(now time.Time) bool {
	return a.ExpiresAt == nil || a.ExpiresAt.After(now)
}

// ApplicationGrant is what one person holds on one application on one cluster,
// with the targets it reaches.
type ApplicationGrant struct {
	ApplicationID uint
	Name          string
	Description   string
	ClusterID     uint
	Level         string
	ExpiresAt     *time.Time
	Targets       []ApplicationTarget
	// Rivals are the targets other applications have where this one has a label
	// target. Nil is "not looked up", and a label target then reaches nothing.
	Rivals []ApplicationTarget
}

// AddRivals gives each grant with a label target the targets other applications
// have in the same places. A label is not a claim nobody else can make: an object
// can carry two labels, and a release can own what a label also matches. Which of
// them counts cannot be decided without knowing the others.
func AddRivals(grants []ApplicationGrant, targets []ApplicationTarget) {
	for i := range grants {
		grant := &grants[i]
		grant.Rivals = []ApplicationTarget{}
		for _, target := range targets {
			if target.ApplicationID != grant.ApplicationID && grant.labelledIn(target.ClusterID, target.Namespace) {
				grant.Rivals = append(grant.Rivals, target)
			}
		}
	}
}

func (g ApplicationGrant) labelledIn(clusterID uint, namespace string) bool {
	return slices.ContainsFunc(g.Targets, func(target ApplicationTarget) bool {
		return target.Kind == TargetLabel && target.ClusterID == clusterID && target.Namespace == namespace
	})
}

// Namespaces are the namespaces the application has something in, sorted.
func (g ApplicationGrant) Namespaces() []string {
	out := []string{}
	for _, target := range g.Targets {
		out = append(out, target.Namespace)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ApplicationNamespaces are the namespaces several grants reach, sorted.
func ApplicationNamespaces(grants []ApplicationGrant) []string {
	out := []string{}
	for _, grant := range grants {
		out = append(out, grant.Namespaces()...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// JoinApplicationGrants turns access rows into what they amount to at an
// instant: per application and cluster, the strongest live level and when the
// last grant of that level ends. Access on a cluster the application has no
// target on reaches nothing and is left out.
func JoinApplicationGrants(apps []Application, rows []ApplicationAccess, now time.Time) []ApplicationGrant {
	type key struct{ app, cluster uint }
	held := map[key]ApplicationAccess{}
	for _, row := range rows {
		if !row.live(now) || !ValidApplicationLevel(row.Level) {
			continue
		}
		at := key{row.ApplicationID, row.ClusterID}
		best, ok := held[at]
		switch {
		case !ok, row.Level != best.Level && row.Level == ApplicationLevelViewer:
			held[at] = row
		case row.Level == best.Level && best.ExpiresAt != nil &&
			(row.ExpiresAt == nil || row.ExpiresAt.After(*best.ExpiresAt)):
			held[at] = row
		}
	}

	out := []ApplicationGrant{}
	for _, app := range apps {
		targets := map[uint][]ApplicationTarget{}
		for _, target := range app.Targets {
			targets[target.ClusterID] = append(targets[target.ClusterID], target)
		}
		for clusterID, here := range targets {
			if row, ok := held[key{app.ID, clusterID}]; ok {
				out = append(out, ApplicationGrant{
					ApplicationID: app.ID, Name: app.Name, Description: app.Description,
					ClusterID: clusterID, Level: row.Level, ExpiresAt: row.ExpiresAt, Targets: here,
				})
			}
		}
	}
	slices.SortFunc(out, func(a, b ApplicationGrant) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ClusterID, b.ClusterID))
	})
	return out
}

// ApplicationGrants returns what a person holds on applications, directly and
// through their groups, on one cluster or on all of them when clusterID is 0.
func (s *Store) ApplicationGrants(ctx context.Context, userID, clusterID uint) ([]ApplicationGrant, error) {
	now := time.Now().UTC()
	query := s.gdb.WithContext(ctx).
		Where("user_id = ? OR group_id IN (?)", userID,
			s.gdb.Model(&UserGroup{}).Select("group_id").Where("user_id = ?", userID)).
		Where(liveGrantCond, now)
	if clusterID != 0 {
		query = query.Where("cluster_id = ?", clusterID)
	}
	rows := []ApplicationAccess{}
	if err := query.Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("application access for user: %w", err)
	}
	if len(rows) == 0 {
		return []ApplicationGrant{}, nil
	}
	ids := []uint{}
	for _, row := range rows {
		ids = append(ids, row.ApplicationID)
	}
	apps, err := s.applications(ctx, ids)
	if err != nil {
		return nil, err
	}
	grants := JoinApplicationGrants(apps, rows, now)
	rivals, err := s.labelRivals(ctx, grants)
	if err != nil {
		return nil, err
	}
	AddRivals(grants, rivals)
	return grants, nil
}

// labelRivals loads every target in the places these grants have a label target,
// and nothing when they have none.
func (s *Store) labelRivals(ctx context.Context, grants []ApplicationGrant) ([]ApplicationTarget, error) {
	clusters, namespaces := []uint{}, []string{}
	for _, grant := range grants {
		for _, target := range grant.Targets {
			if target.Kind == TargetLabel {
				clusters, namespaces = append(clusters, target.ClusterID), append(namespaces, target.Namespace)
			}
		}
	}
	targets := []ApplicationTarget{}
	if len(clusters) == 0 {
		return targets, nil
	}
	if err := s.gdb.WithContext(ctx).Where("cluster_id IN ? AND namespace IN ?", clusters, namespaces).
		Find(&targets).Error; err != nil {
		return nil, fmt.Errorf("list what other applications have there: %w", err)
	}
	return targets, nil
}

// applications loads applications with their targets, by name. A nil ids is all.
func (s *Store) applications(ctx context.Context, ids []uint) ([]Application, error) {
	apps, targets := []Application{}, []ApplicationTarget{}
	query := s.gdb.WithContext(ctx).Order("name asc")
	owned := s.gdb.WithContext(ctx).Order("cluster_id asc, namespace asc, kind asc, value asc")
	if ids != nil {
		query, owned = query.Where("id IN ?", ids), owned.Where("application_id IN ?", ids)
	}
	if err := query.Find(&apps).Error; err != nil {
		return nil, fmt.Errorf("list applications: %w", err)
	}
	if err := owned.Find(&targets).Error; err != nil {
		return nil, fmt.Errorf("list application targets: %w", err)
	}
	byApp := map[uint][]ApplicationTarget{}
	for _, target := range targets {
		byApp[target.ApplicationID] = append(byApp[target.ApplicationID], target)
	}
	for i := range apps {
		apps[i].Targets = byApp[apps[i].ID]
	}
	return apps, nil
}

// Applications lists every application, with its targets and how many people and
// groups hold live access.
func (s *Store) Applications(ctx context.Context) ([]Application, error) {
	return s.countedApplications(ctx, nil)
}

// ApplicationByID loads one application the way Applications lists them.
func (s *Store) ApplicationByID(ctx context.Context, id uint) (*Application, error) {
	apps, err := s.countedApplications(ctx, []uint{id})
	if err != nil {
		return nil, err
	}
	if len(apps) == 0 {
		return nil, ErrNotFound
	}
	return &apps[0], nil
}

func (s *Store) countedApplications(ctx context.Context, ids []uint) ([]Application, error) {
	apps, err := s.applications(ctx, ids)
	if err != nil {
		return nil, err
	}
	counts := []struct {
		ApplicationID uint
		Held          int64
	}{}
	query := s.gdb.WithContext(ctx).Model(&ApplicationAccess{}).
		Select("application_id, count(*) AS held").
		Where(liveGrantCond, time.Now().UTC()).
		Group("application_id")
	if ids != nil {
		query = query.Where("application_id IN ?", ids)
	}
	if err := query.Scan(&counts).Error; err != nil {
		return nil, fmt.Errorf("count application access: %w", err)
	}
	for _, count := range counts {
		for i := range apps {
			if apps[i].ID == count.ApplicationID {
				apps[i].AccessCount = count.Held
			}
		}
	}
	return apps, nil
}

// CreateApplication stores a new application. A name in use is ErrConflict.
func (s *Store) CreateApplication(ctx context.Context, app *Application) error {
	if err := s.gdb.WithContext(ctx).Create(app).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return ErrConflict
		}
		return fmt.Errorf("create application: %w", err)
	}
	return nil
}

// UpdateApplication renames or redescribes an application.
func (s *Store) UpdateApplication(ctx context.Context, id uint, name, description string) error {
	res := s.gdb.WithContext(ctx).Model(&Application{}).Where("id = ?", id).
		Updates(map[string]any{"name": name, "description": description})
	if errors.Is(res.Error, gorm.ErrDuplicatedKey) {
		return ErrConflict
	}
	if res.Error != nil {
		return fmt.Errorf("update application: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteApplication removes an application with its targets and every access to it.
func (s *Store) DeleteApplication(ctx context.Context, id uint) error {
	return s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockApplication(tx, id); err != nil {
			return err
		}
		if err := tx.Where("application_id = ?", id).Delete(&ApplicationTarget{}).Error; err != nil {
			return fmt.Errorf("delete application targets: %w", err)
		}
		if err := tx.Where("application_id = ?", id).Delete(&ApplicationAccess{}).Error; err != nil {
			return fmt.Errorf("delete application access: %w", err)
		}
		if err := tx.Delete(&Application{}, id).Error; err != nil {
			return fmt.Errorf("delete application: %w", err)
		}
		return nil
	})
}

// lockApplication holds the application's row, so a change to what it is made of
// and a grant on it cannot pass each other.
func lockApplication(tx *gorm.DB, id uint) error {
	var app Application
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&app, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load application: %w", err)
	}
	return nil
}

// TargetOwnedError is a target that already belongs to another application.
type TargetOwnedError struct {
	Target      ApplicationTarget
	Application Application
}

func (e *TargetOwnedError) Error() string {
	return e.Target.Value + " in " + e.Target.Namespace + " already belongs to " + e.Application.Name
}

// Is lets a caller that does not care whose it is test for ErrConflict.
func (e *TargetOwnedError) Is(target error) bool { return target == ErrConflict }

// SetApplicationTargets is ReplaceApplicationTargets for a caller with no use for
// the access it removed.
func (s *Store) SetApplicationTargets(ctx context.Context, id uint, targets []ApplicationTarget) error {
	_, err := s.ReplaceApplicationTargets(ctx, id, targets)
	return err
}

// AccessWithoutTargets are the access rows on clusters where an application has
// nothing left. They go with the last target: kept, they would come back to life
// with the next thing added there, for people nobody chose then.
func AccessWithoutTargets(rows []ApplicationAccess, targets []ApplicationTarget) []ApplicationAccess {
	out := []ApplicationAccess{}
	for _, row := range rows {
		if !slices.ContainsFunc(targets, func(target ApplicationTarget) bool { return target.ClusterID == row.ClusterID }) {
			out = append(out, row)
		}
	}
	return out
}

// ReplaceApplicationTargets replaces an application's whole set of targets and
// returns the access that ended with it; see AccessWithoutTargets. A target that
// belongs to another application is a *TargetOwnedError and changes nothing.
func (s *Store) ReplaceApplicationTargets(ctx context.Context, id uint, targets []ApplicationTarget) ([]ApplicationAccess, error) {
	removed := []ApplicationAccess{}
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockApplication(tx, id); err != nil {
			return err
		}
		if err := targetOwnedElsewhere(tx, id, targets); err != nil {
			return err
		}
		current := []ApplicationTarget{}
		if err := tx.Where("application_id = ?", id).Find(&current).Error; err != nil {
			return fmt.Errorf("load application targets: %w", err)
		}
		// What stays keeps its row, and with it its id.
		for _, had := range current {
			if slices.ContainsFunc(targets, had.Same) {
				continue
			}
			if err := tx.Delete(&ApplicationTarget{}, had.ID).Error; err != nil {
				return fmt.Errorf("delete application target: %w", err)
			}
		}
		for _, want := range targets {
			if slices.ContainsFunc(current, want.Same) {
				continue
			}
			want.ID, want.ApplicationID = 0, id
			if err := tx.Create(&want).Error; err != nil {
				if errors.Is(err, gorm.ErrDuplicatedKey) {
					return ErrConflict
				}
				return fmt.Errorf("create application target: %w", err)
			}
		}
		rows := []ApplicationAccess{}
		if err := tx.Where("application_id = ?", id).Order("id asc").Find(&rows).Error; err != nil {
			return fmt.Errorf("load application access: %w", err)
		}
		removed = AccessWithoutTargets(rows, targets)
		for _, row := range removed {
			if err := tx.Delete(&ApplicationAccess{}, row.ID).Error; err != nil {
				return fmt.Errorf("delete application access: %w", err)
			}
		}
		return nil
	})
	if errors.Is(err, ErrConflict) {
		// Another application took one between the check and the write: say whose.
		if owned := targetOwnedElsewhere(s.gdb.WithContext(ctx), id, targets); owned != nil {
			return nil, owned
		}
	}
	if err != nil {
		return nil, err
	}
	return removed, nil
}

func targetOwnedElsewhere(tx *gorm.DB, id uint, targets []ApplicationTarget) error {
	for _, want := range targets {
		taken := ApplicationTarget{}
		err := tx.Where("application_id <> ? AND cluster_id = ? AND namespace = ? AND kind = ? AND value = ?",
			id, want.ClusterID, want.Namespace, want.Kind, want.Value).Take(&taken).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check application target: %w", err)
		}
		owner := Application{}
		if err := tx.First(&owner, taken.ApplicationID).Error; err != nil {
			return fmt.Errorf("load the application a target belongs to: %w", err)
		}
		return &TargetOwnedError{Target: want, Application: owner}
	}
	return nil
}

// ApplicationAccessList lists every access to an application, ended ones
// included: an administrator has to be able to see and remove those.
func (s *Store) ApplicationAccessList(ctx context.Context, applicationID uint) ([]ApplicationAccess, error) {
	rows := []ApplicationAccess{}
	if err := s.gdb.WithContext(ctx).Where("application_id = ?", applicationID).
		Order("id asc").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list application access: %w", err)
	}
	return rows, nil
}

// ErrNoTargetOnCluster refuses access on a cluster the application is not on.
var ErrNoTargetOnCluster = errors.New("the application has nothing on that cluster")

// SetApplicationAccess gives access, replacing the level and expiry of what the
// same person or group already holds on that application and cluster. It returns
// what was there before, or nil.
func (s *Store) SetApplicationAccess(ctx context.Context, access *ApplicationAccess) (*ApplicationAccess, error) {
	if (access.UserID == nil) == (access.GroupID == nil) {
		return nil, errors.New("application access is for one person or one group")
	}
	var before *ApplicationAccess
	err := s.gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockApplication(tx, access.ApplicationID); err != nil {
			return err
		}
		var targets int64
		if err := tx.Model(&ApplicationTarget{}).
			Where("application_id = ? AND cluster_id = ?", access.ApplicationID, access.ClusterID).
			Count(&targets).Error; err != nil {
			return fmt.Errorf("count application targets: %w", err)
		}
		if targets == 0 {
			return ErrNoTargetOnCluster
		}
		query := tx.Where("application_id = ? AND cluster_id = ?", access.ApplicationID, access.ClusterID)
		if access.UserID != nil {
			query = query.Where("user_id = ?", *access.UserID)
		} else {
			query = query.Where("group_id = ?", *access.GroupID)
		}
		held := ApplicationAccess{}
		err := query.Take(&held).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if err := tx.Create(access).Error; err != nil {
				return fmt.Errorf("create application access: %w", err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("load application access: %w", err)
		}
		before = &held
		access.ID, access.CreatedAt = held.ID, held.CreatedAt
		if err := tx.Model(&ApplicationAccess{}).Where("id = ?", held.ID).
			Updates(map[string]any{"level": access.Level, "expires_at": access.ExpiresAt}).Error; err != nil {
			return fmt.Errorf("update application access: %w", err)
		}
		return nil
	})
	return before, err
}

// DeleteApplicationAccess removes one access of an application and returns it.
func (s *Store) DeleteApplicationAccess(ctx context.Context, applicationID, id uint) (*ApplicationAccess, error) {
	row := ApplicationAccess{}
	res := s.gdb.WithContext(ctx).Clauses(clause.Returning{}).
		Where("application_id = ? AND id = ?", applicationID, id).Delete(&row)
	if res.Error != nil {
		return nil, fmt.Errorf("delete application access: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return nil, ErrNotFound
	}
	return &row, nil
}

// deleteApplicationsOnCluster drops what applications had on a cluster that is
// being removed. The applications stay: they may be on others.
func deleteApplicationsOnCluster(tx *gorm.DB, clusterID uint) error {
	if err := tx.Where("cluster_id = ?", clusterID).Delete(&ApplicationTarget{}).Error; err != nil {
		return fmt.Errorf("delete application targets: %w", err)
	}
	if err := tx.Where("cluster_id = ?", clusterID).Delete(&ApplicationAccess{}).Error; err != nil {
		return fmt.Errorf("delete application access: %w", err)
	}
	return nil
}

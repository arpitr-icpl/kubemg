package api

import (
	"context"
	"slices"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

// fakeApplications stands in for applications, application_targets and
// application_access. The rules that need the database (uniqueness under a race)
// are tested in pkg/db; what a person ends up holding is the same function here
// and there.
type fakeApplications struct {
	apps      []db.Application
	appAccess []db.ApplicationAccess
	appSeq    uint
	// appsErr makes the tables unreadable.
	appsErr error
}

func (f *fakeApplications) seq() uint { f.appSeq++; return f.appSeq }

func (f *fakeApplications) at(id uint) int {
	return slices.IndexFunc(f.apps, func(app db.Application) bool { return app.ID == id })
}

func (f *fakeStore) ApplicationGrants(_ context.Context, userID, clusterID uint) ([]db.ApplicationGrant, error) {
	if f.appsErr != nil {
		return nil, f.appsErr
	}
	mine := []db.ApplicationAccess{}
	for _, row := range f.appAccess {
		direct := row.UserID != nil && *row.UserID == userID
		inherited := row.GroupID != nil && f.members[*row.GroupID][userID]
		if (direct || inherited) && (clusterID == 0 || row.ClusterID == clusterID) {
			mine = append(mine, row)
		}
	}
	grants, all := db.JoinApplicationGrants(f.apps, mine, time.Now()), []db.ApplicationTarget{}
	for _, app := range f.apps {
		for _, target := range app.Targets {
			target.ApplicationID = app.ID
			all = append(all, target)
		}
	}
	db.AddRivals(grants, all)
	return grants, nil
}

func (f *fakeApplications) Applications(context.Context) ([]db.Application, error) {
	if f.appsErr != nil {
		return nil, f.appsErr
	}
	out := slices.Clone(f.apps)
	for i := range out {
		for _, row := range f.appAccess {
			if row.ApplicationID == out[i].ID {
				out[i].AccessCount++
			}
		}
	}
	return out, nil
}

func (f *fakeApplications) ApplicationByID(ctx context.Context, id uint) (*db.Application, error) {
	apps, err := f.Applications(ctx)
	if err != nil {
		return nil, err
	}
	if at := f.at(id); at >= 0 {
		return &apps[at], nil
	}
	return nil, db.ErrNotFound
}

func (f *fakeApplications) CreateApplication(_ context.Context, app *db.Application) error {
	if slices.ContainsFunc(f.apps, func(one db.Application) bool { return one.Name == app.Name }) {
		return db.ErrConflict
	}
	app.ID, app.CreatedAt = f.seq(), time.Now().UTC()
	f.apps = append(f.apps, *app)
	return nil
}

func (f *fakeApplications) UpdateApplication(_ context.Context, id uint, name, description string) error {
	for _, app := range f.apps {
		if app.Name == name && app.ID != id {
			return db.ErrConflict
		}
	}
	f.apps[f.at(id)].Name, f.apps[f.at(id)].Description = name, description
	return nil
}

func (f *fakeApplications) DeleteApplication(_ context.Context, id uint) error {
	f.apps = slices.Delete(f.apps, f.at(id), f.at(id)+1)
	f.appAccess = slices.DeleteFunc(f.appAccess, func(row db.ApplicationAccess) bool { return row.ApplicationID == id })
	return nil
}

func (f *fakeApplications) ReplaceApplicationTargets(_ context.Context, id uint, targets []db.ApplicationTarget) ([]db.ApplicationAccess, error) {
	for _, target := range targets {
		for _, app := range f.apps {
			if app.ID != id && slices.ContainsFunc(app.Targets, target.Same) {
				return nil, &db.TargetOwnedError{Target: target, Application: app}
			}
		}
	}
	for i := range targets {
		targets[i].ID, targets[i].ApplicationID = f.seq(), id
	}
	f.apps[f.at(id)].Targets = targets
	held, _ := f.ApplicationAccessList(context.Background(), id)
	ended := db.AccessWithoutTargets(held, targets)
	f.appAccess = slices.DeleteFunc(f.appAccess, func(row db.ApplicationAccess) bool {
		return slices.ContainsFunc(ended, func(one db.ApplicationAccess) bool { return one.ID == row.ID })
	})
	return ended, nil
}

func (f *fakeApplications) ApplicationAccessList(_ context.Context, id uint) ([]db.ApplicationAccess, error) {
	return slices.DeleteFunc(slices.Clone(f.appAccess), func(row db.ApplicationAccess) bool { return row.ApplicationID != id }), nil
}

func (f *fakeApplications) SetApplicationAccess(_ context.Context, access *db.ApplicationAccess) (*db.ApplicationAccess, error) {
	if !slices.ContainsFunc(f.apps[f.at(access.ApplicationID)].Targets, func(target db.ApplicationTarget) bool {
		return target.ClusterID == access.ClusterID
	}) {
		return nil, db.ErrNoTargetOnCluster
	}
	same := func(a, b *uint) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
	for i, row := range f.appAccess {
		if row.ApplicationID == access.ApplicationID && row.ClusterID == access.ClusterID &&
			same(row.UserID, access.UserID) && same(row.GroupID, access.GroupID) {
			access.ID, access.CreatedAt = row.ID, row.CreatedAt
			f.appAccess[i] = *access
			return &row, nil
		}
	}
	access.ID, access.CreatedAt = f.seq(), time.Now().UTC()
	f.appAccess = append(f.appAccess, *access)
	return nil, nil
}

func (f *fakeApplications) DeleteApplicationAccess(_ context.Context, applicationID, id uint) (*db.ApplicationAccess, error) {
	for i, row := range f.appAccess {
		if row.ID == id && row.ApplicationID == applicationID {
			f.appAccess = slices.Delete(f.appAccess, i, i+1)
			return &row, nil
		}
	}
	return nil, db.ErrNotFound
}

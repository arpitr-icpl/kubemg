package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/db"
	"github.com/kubemg/kubemg/backend/pkg/observability"
)

/*
 * Alarming on new Helm drift.
 *
 * The background check finds what differs; this decides what of it is new since
 * the check before. The last results are the baseline, so it survives a restart
 * and another replica taking over.
 *
 *   - A release's first comparison is where it stands, and alarms on nothing.
 *   - An object that could not be read keeps what was last known about it. One
 *     that drifts while it is unreadable alarms once it is read again; one that
 *     was never read does not.
 *   - Nothing is concluded while the newest run has not succeeded: during an
 *     upgrade, and after a failed one, the cluster differs because of Helm.
 *   - What looks new is read a second time before it alarms, so an upgrade that
 *     started in the middle of the check does not.
 */

// newHelmDrift names the objects of a release that newly differ, and writes what
// the next check has to compare with into row.Known. before is the release as
// the last check left it, or nil.
func newHelmDrift(before, row *db.HelmDriftRelease) []string {
	var known []string
	if before != nil {
		known = before.Known
	}
	nothingCompared := row.Status == driftUnknown && len(row.Unread) == 0
	if nothingCompared || row.ComparedRevision != row.Revision {
		row.Known = known
		return nil
	}

	row.Known = slices.Clone(row.Drifted)
	if row.Known == nil {
		row.Known = []string{}
	}
	for _, object := range row.Unread {
		if known == nil || slices.Contains(known, object) {
			row.Known = append(row.Known, object)
		}
	}
	if known == nil {
		return nil
	}
	var found []string
	for _, object := range row.Drifted {
		if !slices.Contains(known, object) {
			found = append(found, object)
		}
	}
	return found
}

// settle carries each release's baseline forward, in place, and returns what to
// alarm on.
func (w *helmDriftWatch) settle(ctx context.Context, cluster *db.Cluster,
	before, releases []db.HelmDriftRelease,
) []observability.Signal {
	type releaseKey struct{ namespace, name string }
	last := map[releaseKey]*db.HelmDriftRelease{}
	for i := range before {
		last[releaseKey{before[i].Namespace, before[i].Name}] = &before[i]
	}
	armed := watched(w.rules(), cluster.ID)

	var signals []observability.Signal
	for i := range releases {
		row := &releases[i]
		previous := last[releaseKey{row.Namespace, row.Name}]
		found := newHelmDrift(previous, row)
		if len(found) == 0 || !armed {
			continue
		}
		report, err := w.again(ctx, cluster, row.Namespace, row.Name)
		if err != nil {
			// Not confirmed, so still new to the next check.
			row.Known = previous.Known
			continue
		}
		again := helmDriftRow(row.Namespace, row.Name, report)
		confirmed := []string{}
		for _, object := range newHelmDrift(previous, &again) {
			if slices.Contains(found, object) {
				confirmed = append(confirmed, object)
				continue
			}
			again.Known = slices.DeleteFunc(again.Known, func(known string) bool { return known == object })
		}
		*row = again
		if len(confirmed) > 0 {
			signal := helmDriftSignal(cluster, *row, confirmed, w.now())
			username, sentence := driftSignalWrite(ctx, w.store, cluster.ID, report, row.Namespace, confirmed,
				w.keepsEveryWrite(ctx))
			signal.Username = username
			signal.Message += sentence
			signals = append(signals, signal)
		}
	}
	return signals
}

// again reads and compares one release once more, from its history on.
func (w *helmDriftWatch) again(ctx context.Context, cluster *db.Cluster, namespace, name string) (helmDriftReport, error) {
	read, ok := w.reader(ctx, cluster)
	if !ok {
		return helmDriftReport{}, errHelmDriftOffline
	}
	history, err := helmHistory(read, namespace, name)
	if err != nil {
		return helmDriftReport{}, err
	}
	if len(history) == 0 {
		return helmDriftReport{}, errors.New("its release record could not be read")
	}
	return newHelmDriftCheck(read, nil).release(namespace, history), nil
}

// helmDriftSignalNames is how many objects a message names.
const helmDriftSignalNames = 10

// helmDriftSignal is one alarm per release, naming objects and never a value.
func helmDriftSignal(cluster *db.Cluster, row db.HelmDriftRelease, found []string, at time.Time) observability.Signal {
	verb := "differs"
	if len(found) > 1 {
		verb = "differ"
	}
	names := strings.Join(found[:min(len(found), helmDriftSignalNames)], ", ")
	if more := len(found) - helmDriftSignalNames; more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	// The objects are in the fingerprint, hashed for its length, so a second
	// object drifting inside the cool-off is not taken for the first.
	objects := sha256.Sum256([]byte(strings.Join(found, "\n")))
	return observability.Signal{
		Source:      observability.SourceHelmDrift,
		At:          at,
		ClusterID:   cluster.ID,
		Cluster:     cluster.Name,
		Namespace:   row.Namespace,
		Reason:      "HelmDrift",
		Object:      "release/" + row.Name,
		Application: row.Name,
		Message: fmt.Sprintf("%s now %s from what Helm release %s in %s installed (revision %d). "+
			"The next upgrade may overwrite it.", names, verb, row.Name, row.Namespace, row.ComparedRevision),
		Fingerprint: fmt.Sprintf("%s/%d/%s/%s/%x", observability.SourceHelmDrift, cluster.ID,
			row.Namespace, row.Name, objects[:6]),
	}
}

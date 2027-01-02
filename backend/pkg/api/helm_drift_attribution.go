package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/bastion"
	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * Who changed it, as far as KubeMG can know: the last write to a drifted object
 * that went through it since Helm recorded the revision. gitops_attribution.go
 * has the rule and its limits, and they are the same here: an administrator
 * reads anyone's writes, anyone else their own, and no answer means no write
 * came this way, never that nobody made one.
 *
 * A write is not proof of the difference it is shown beside. It is the last one
 * to the object, and the wording says no more than that.
 */

const (
	// maxAttributedObjects bounds the trail reads of one report.
	maxAttributedObjects = 25
	// driftTrailRows is how far back one object's writes are looked through for
	// one that changed it.
	driftTrailRows = 50
)

var errDriftTrailTooLong = errors.New("none of the latest writes changed the object")

// lastDriftWrite is the newest write that changed the object, or nil. A non-zero
// userID narrows it to that account's.
func lastDriftWrite(ctx context.Context, trail auditTrailReader, clusterID uint, object helmDriftObject,
	since time.Time, userID uint,
) (*gitopsChange, error) {
	if object.plural == "" {
		return nil, nil
	}
	events, total, err := trail.ListAuditEvents(ctx, db.AuditFilter{
		ClusterID: clusterID, UserID: userID, Verbs: gitopsWriteVerbs,
		Namespace: object.Namespace, Resource: object.plural, Name: object.Name,
		SucceededOnly: true, Since: &since, Limit: driftTrailRows,
	})
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		// An empty namespace filter matches every namespace.
		if event.Namespace == object.Namespace && changesObject(event.Path) {
			return &gitopsChange{Username: event.Username, Verb: event.Verb, At: event.At}, nil
		}
	}
	if total > int64(len(events)) {
		return nil, errDriftTrailTooLong
	}
	return nil, nil
}

// changesObject tells a write to an object from a rehearsal of one, and from a
// call on something below it, such as a token made for a ServiceAccount.
func changesObject(path string) bool {
	if parsed, err := url.Parse(path); err != nil || parsed.Query().Has("dryRun") {
		return false
	}
	subresource := bastion.ParsePath(path).Subresource
	return subresource == "" || subresource == "scale"
}

// driftWritesSince is where the release's own writes end. Helm records a
// revision after writing its objects, and the record's time has no fraction.
func driftWritesSince(report helmDriftReport) (time.Time, bool) {
	return report.written.Add(time.Second), !report.written.IsZero()
}

// keepsEveryWrite reports whether the audit trail is set to hold every verb that
// changes an object. Without one, no write found proves nothing.
func (s *server) keepsEveryWrite(ctx context.Context) bool {
	policy := s.auditPolicySnapshot(ctx)
	for _, verb := range gitopsWriteVerbs {
		if !policy.Records(verb, 200, false, false) {
			return false
		}
	}
	return true
}

// attributeHelmDrift names the last write on each object that differs, and says
// in the report's notices what a missing name means.
func attributeHelmDrift(ctx context.Context, trail auditTrailReader, user *db.User, clusterID uint,
	report *helmDriftReport, keepsEveryWrite bool,
) {
	var differing []*helmDriftObject
	for _, status := range []string{driftDrifted, driftExtra} {
		for i := range report.Objects {
			if report.Objects[i].Status == status {
				differing = append(differing, &report.Objects[i])
			}
		}
	}
	if len(differing) == 0 {
		return
	}
	say := func(notice string) { report.Notices = append(report.Notices, notice) }
	since, known := driftWritesSince(*report)
	if !known {
		say("When Helm recorded this revision is not known, so changes made since cannot be told from its own.")
		return
	}
	userID := user.ID
	if user.IsAdmin() {
		userID = 0
	}

	unnamed := false
	for _, object := range differing[:min(len(differing), maxAttributedObjects)] {
		change, err := lastDriftWrite(ctx, trail, clusterID, *object, since, userID)
		if err != nil {
			say(attributionUnreadable)
			return
		}
		object.Change = change
		unnamed = unnamed || change == nil
	}
	if len(differing) > maxAttributedObjects {
		say(fmt.Sprintf("Who changed it is looked up for the first %d objects that differ.", maxAttributedObjects))
	}
	switch {
	case !unnamed:
	case userID != 0:
		say("Only your own changes through KubeMG are named. An administrator sees everyone's. " + driftOutside)
	case !keepsEveryWrite:
		say("The audit trail is set not to keep every write, so a change through KubeMG can be missing here. " + driftOutside)
	default:
		say("Where no change is named, none went through KubeMG since Helm recorded this revision. " + driftOutside)
	}
}

const driftOutside = "A change made outside KubeMG leaves no record here."

// driftSignalWrite is the alarm's answer: the newest write to any of the objects
// it names, and the sentence that says so.
func driftSignalWrite(ctx context.Context, trail auditTrailReader, clusterID uint, report helmDriftReport,
	namespace string, found []string, keepsEveryWrite bool,
) (username, sentence string) {
	since, known := driftWritesSince(report)
	if !known {
		return "", ""
	}
	// Past the limit, finding none says nothing about the rest.
	keepsEveryWrite = keepsEveryWrite && len(found) <= helmDriftSignalNames
	found = found[:min(len(found), helmDriftSignalNames)]
	var last *gitopsChange
	var on string
	for _, object := range report.Objects {
		ref := object.refFrom(namespace)
		if object.Status != driftDrifted || !slices.Contains(found, ref) {
			continue
		}
		// Everyone's: an alarm channel is an administrator's.
		change, err := lastDriftWrite(ctx, trail, clusterID, object, since, 0)
		if err != nil {
			return "", ""
		}
		if change != nil && (last == nil || change.At.After(last.At)) {
			last, on = change, ref
		}
	}
	switch {
	case last != nil:
		return last.Username, fmt.Sprintf(" Last write through KubeMG: %s of %s by %s at %s.",
			last.Verb, on, last.Username, last.At.UTC().Format(time.RFC3339))
	case keepsEveryWrite:
		return "", " No write to it went through KubeMG since Helm recorded the revision. " + driftOutside
	}
	return "", ""
}

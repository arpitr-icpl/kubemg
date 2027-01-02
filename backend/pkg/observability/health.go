package observability

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/kubemg/kubemg/backend/pkg/db"
)

/*
 * One cluster's line on the fleet health page: are volumes filling up, and is
 * anything firing.
 *
 * It answers "clear" only when the source answered *and* had something to say.
 * A backend with no volume series and an Alertmanager holding no alert at all
 * are both what a broken pipeline looks like, so both are "unknown". A page that
 * turned them green would be wrong exactly when somebody relies on it.
 */

// HealthState is what one half of the line amounts to.
type HealthState string

// The three answers. Unknown always carries a reason.
const (
	HealthProblem HealthState = "problem"
	HealthClear   HealthState = "clear"
	HealthUnknown HealthState = "unknown"
)

const (
	// volumeWarningShare and volumeCriticalShare are kubernetes-mixin's own
	// lines for KubePersistentVolumeFillingUp: 15% and 3% left.
	volumeWarningShare  = 0.85
	volumeCriticalShare = 0.97
	// maxHealthItems is how many volumes and alerts a cluster's line names, worst
	// first. The counts are exact; the cluster's own pages hold the rest.
	maxHealthItems = 20
)

// VolumeHealth is the volume half.
type VolumeHealth struct {
	State  HealthState `json:"state"`
	Reason string      `json:"reason,omitempty"`
	// Over is how many volumes passed the warning line, Critical how many of
	// those passed the critical one.
	Over     int `json:"over"`
	Critical int `json:"critical"`
	// Reporting is how many claims have a usage reading at all. The kubelet
	// reports one only while a running pod mounts it, and only where the driver
	// supports it. Bound is how many bound claims kube-state-metrics knows, nil
	// without it, so the difference can be said instead of passing for clear.
	Reporting int            `json:"reporting"`
	Bound     *int           `json:"bound"`
	Items     []FillingClaim `json:"items"`
}

// FillingClaim is one volume over the line.
type FillingClaim struct {
	Namespace   string  `json:"namespace"`
	Name        string  `json:"name"`
	UsedPercent float64 `json:"used_percent"`
	// Of is what is running out: "space" or "inodes".
	Of       string `json:"of"`
	Critical bool   `json:"critical"`
}

// AlertHealth is the alert half. Warning counts every alert that is not
// critical, info or none: a severity KubeMG does not know is not one it may
// play down.
type AlertHealth struct {
	State    HealthState `json:"state"`
	Reason   string      `json:"reason,omitempty"`
	Critical int         `json:"critical"`
	Warning  int         `json:"warning"`
	Info     int         `json:"info"`
	// Muted are silenced or inhibited: known to somebody, so not a problem here.
	Muted int           `json:"muted"`
	Items []FiringAlert `json:"items"`
}

// FiringAlert is an alert as the fleet page names it.
type FiringAlert struct {
	Name      string    `json:"name"`
	Namespace string    `json:"namespace,omitempty"`
	Severity  string    `json:"severity,omitempty"`
	StartsAt  time.Time `json:"starts_at"`
}

// UnknownVolumes is a volume half with nothing to read from.
func UnknownVolumes(reason string) VolumeHealth {
	return VolumeHealth{State: HealthUnknown, Reason: reason, Items: []FillingClaim{}}
}

// UnknownAlerts is an alert half with nothing to read from.
func UnknownAlerts(reason string) AlertHealth {
	return AlertHealth{State: HealthUnknown, Reason: reason, Items: []FiringAlert{}}
}

// healthLabel tells the parts of the one volume query apart.
const healthLabel = "kubemg_health"

// volumeHealthQuery asks for everything the volume half needs in one query, so
// a cluster is asked once and the counts are of the same instant as the rows.
//
// What is used is one minus what is *available*, as in kubernetes-mixin: a
// filesystem keeps blocks back that an application cannot write to, and it is
// full when none are available. A ReadOnlyMany claim is left out, since nobody
// can fill it.
func volumeHealthQuery(scope Scope) (string, error) {
	namespaces, err := scope.resolveNamespace("")
	if err != nil {
		return "", err
	}
	metric := func(name string, matchers ...string) string {
		if len(namespaces) > 0 {
			matchers = append(matchers, `namespace=~"`+promLabelAlternation(namespaces)+`"`)
		}
		return name + "{" + strings.Join(matchers, ",") + "}"
	}
	const claim = "(namespace, persistentvolumeclaim)"
	used := func(left, whole string) string {
		return fmt.Sprintf("(max by %s (1 - %s / (%s > 0)) unless on %s (%s == 1))", claim,
			metric(left), metric(whole), claim,
			metric("kube_persistentvolumeclaim_access_mode", `access_mode="ReadOnlyMany"`))
	}
	space := used("kubelet_volume_stats_available_bytes", "kubelet_volume_stats_capacity_bytes")
	inodes := used("kubelet_volume_stats_inodes_free", "kubelet_volume_stats_inodes")
	part := func(name, expression string) string {
		return fmt.Sprintf(`label_replace(%s, "%s", "%s", "", "")`, expression, healthLabel, name)
	}
	return strings.Join([]string{
		part("space", fmt.Sprintf("%s > %g", space, volumeWarningShare)),
		part("inodes", fmt.Sprintf("%s > %g", inodes, volumeWarningShare)),
		part("reporting", "count("+space+")"),
		part("bound", "count("+metric("kube_persistentvolumeclaim_status_phase", `phase="Bound"`)+" == 1)"),
	}, " or "), nil
}

// ReadVolumeHealth reads the volume half. It never fails: what went wrong is the
// reason the answer is unknown.
func ReadVolumeHealth(ctx context.Context, target Target, tunnel TunnelCall, scope Scope) VolumeHealth {
	if target.Kind != db.SourceMetrics {
		return UnknownVolumes("this datasource does not serve metrics")
	}
	if err := target.Validate(); err != nil {
		return UnknownVolumes(err.Error())
	}
	query, err := volumeHealthQuery(scope)
	if err != nil {
		return UnknownVolumes(err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	status, body, err := callLimited(ctx, target, "/api/v1/query?"+url.Values{"query": {query}}.Encode(),
		tunnel, maxQueryBody, queryTimeout)
	if err != nil {
		return UnknownVolumes(err.Error())
	}
	if status != http.StatusOK {
		return UnknownVolumes(explain(target, status, body))
	}
	return volumeHealthOf(body)
}

func volumeHealthOf(body []byte) VolumeHealth {
	var payload vectorResponse
	if err := json.Unmarshal(body, &payload); err != nil || payload.Status != "success" {
		if payload.Error != "" {
			return UnknownVolumes(payload.Error)
		}
		return UnknownVolumes("the datasource returned an unreadable answer")
	}

	out := VolumeHealth{Items: []FillingClaim{}}
	worst := map[string]FillingClaim{}
	for _, entry := range payload.Data.Result {
		_, value, ok := decodeSample(entry.Value)
		if !ok {
			continue
		}
		switch part := entry.Metric[healthLabel]; part {
		case "reporting":
			out.Reporting = int(value)
		case "bound":
			bound := int(value)
			out.Bound = &bound
		case "space", "inodes":
			row := FillingClaim{Namespace: entry.Metric["namespace"], Name: entry.Metric["persistentvolumeclaim"],
				UsedPercent: math.Round(value*1000) / 10, Of: part, Critical: value > volumeCriticalShare}
			key := row.Namespace + "/" + row.Name
			// A claim short of both is one claim, named by what is shorter.
			if known, seen := worst[key]; !seen || row.UsedPercent > known.UsedPercent {
				worst[key] = row
			}
		}
	}
	for _, row := range worst {
		out.Over++
		if row.Critical {
			out.Critical++
		}
		out.Items = append(out.Items, row)
	}
	slices.SortFunc(out.Items, func(a, b FillingClaim) int {
		switch {
		case a.UsedPercent > b.UsedPercent:
			return -1
		case a.UsedPercent < b.UsedPercent:
			return 1
		}
		return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})
	if len(out.Items) > maxHealthItems {
		out.Items = out.Items[:maxHealthItems]
	}

	switch {
	case out.Over > 0:
		out.State = HealthProblem
	case out.Reporting > 0:
		out.State = HealthClear
	default:
		out.State = HealthUnknown
		out.Reason = "No volume reports its usage. The cluster's Prometheus has to scrape the kubelet, " +
			"and a volume reports only while a running pod mounts it."
	}
	return out
}

// ReadAlertHealth reads the alert half, narrowed like ListAlerts.
func ReadAlertHealth(ctx context.Context, target Target, tunnel TunnelCall, scope Scope) AlertHealth {
	raw, err := readAlerts(ctx, target, tunnel)
	if err != nil {
		return UnknownAlerts(err.Error())
	}
	return alertHealthOf(raw, scope)
}

func alertHealthOf(raw []amAlert, scope Scope) AlertHealth {
	// A working pipeline always holds one: kube-prometheus ships Watchdog for
	// exactly this. None at all is what a Prometheus that stopped sending leaves.
	// It is asked of every alert, not only the caller's, and says nothing of them.
	if len(raw) == 0 {
		return UnknownAlerts("Alertmanager holds no alert at all, not even an always-firing one such as Watchdog, " +
			"so nothing shows that the cluster's rules reach it.")
	}
	out := AlertHealth{State: HealthClear, Items: []FiringAlert{}}
	firing := []Alert{}
	for _, item := range raw {
		namespace := item.Labels["namespace"]
		if !scope.Unscoped() && (namespace == "" || !scope.Allows(namespace)) {
			continue
		}
		alert := toAlert(item)
		switch {
		case alert.Severity == "none":
			// Watchdog and InfoInhibitor: the pipeline's own, never a problem.
		case alert.State != AlertFiring:
			out.Muted++
		case alert.Severity == "info":
			out.Info++
		case alert.Severity == "critical":
			out.Critical++
			firing = append(firing, alert)
		default:
			out.Warning++
			firing = append(firing, alert)
		}
	}
	if len(firing) > 0 {
		out.State = HealthProblem
	}
	slices.SortStableFunc(firing, func(a, b Alert) int {
		if order := alertRank(a) - alertRank(b); order != 0 {
			return order
		}
		return b.StartsAt.Compare(a.StartsAt)
	})
	for _, alert := range firing[:min(len(firing), maxHealthItems)] {
		out.Items = append(out.Items, FiringAlert{Name: alert.Name, Namespace: alert.Namespace,
			Severity: alert.Severity, StartsAt: alert.StartsAt})
	}
	return out
}

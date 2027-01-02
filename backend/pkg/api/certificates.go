package api

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

/*
 * Certificates close to expiry, as cert-manager reports them.
 *
 * Only the status of cert-manager's Certificate objects is read, as the person
 * asking. The Secret holding the certificate itself is never read: the expiry
 * date and the planned renewal are both in the status, and a Secret would bring
 * the private key with it.
 *
 * Expiry and a late renewal are worked out from the times and not from Ready. A
 * cert-manager that has stopped leaves every Certificate saying Ready.
 */

const certManagerGroup = "/apis/cert-manager.io/v1"

const (
	// maxRenewalGrace is the longest a renewal may be overdue before it counts
	// as late. cert-manager retries a failed issuance after an hour and then
	// after twice as long each time, so one retry is not a problem yet.
	maxRenewalGrace = 24 * time.Hour
	// maxListedCertificates is how many lines one cluster sends. The counts
	// cover all of them.
	maxListedCertificates = 50
	// maxCertificateNames is how many of a certificate's DNS names are sent.
	maxCertificateNames = 3
)

// certificateWindows are the "expires within" choices, in days.
var certificateWindows = []int{7, 14, 30, 60, 90}

const defaultCertificateWindow = 30

// The states, in the order somebody should look at them.
const (
	certExpired     = "expired"
	certRenewalLate = "renewal_late"
	certNotReady    = "not_ready"
	certExpiring    = "expiring"
	certRenews      = "renews"
	certFine        = "fine"
)

var certificateOrder = map[string]int{
	certExpired: 0, certRenewalLate: 1, certNotReady: 2, certExpiring: 3, certRenews: 4, certFine: 5,
}

// certificateObject is the part of a Certificate that is read.
type certificateObject struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		CommonName string   `json:"commonName"`
		DNSNames   []string `json:"dnsNames"`
		IssuerRef  struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"issuerRef"`
	} `json:"spec"`
	Status struct {
		NotAfter    *time.Time `json:"notAfter"`
		RenewalTime *time.Time `json:"renewalTime"`
		Conditions  []struct {
			Type    string `json:"type"`
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"conditions"`
	} `json:"status"`
}

// certificateLine is one certificate on the page.
type certificateLine struct {
	Namespace   string     `json:"namespace"`
	Name        string     `json:"name"`
	State       string     `json:"state"`
	NotAfter    *time.Time `json:"not_after,omitempty"`
	RenewalTime *time.Time `json:"renewal_time,omitempty"`
	// Names is the first few DNS names, or the common name; NameCount is all.
	Names     []string `json:"names"`
	NameCount int      `json:"name_count"`
	Issuer    string   `json:"issuer"`
	// Message is cert-manager's own reason a certificate is not ready.
	Message string `json:"message,omitempty"`
}

// readyCondition is whether cert-manager says the certificate is ready, and what
// it says when it is not. No condition is not ready.
func (o certificateObject) readyCondition() (bool, string) {
	for _, condition := range o.Status.Conditions {
		if condition.Type == "Ready" {
			if condition.Status == "True" {
				return true, ""
			}
			return false, condition.Message
		}
	}
	return false, ""
}

// certificateState classifies one certificate; the first rule that fits wins.
func certificateState(object certificateObject, now time.Time, window time.Duration) string {
	expiry, renewal := object.Status.NotAfter, object.Status.RenewalTime
	if expiry == nil {
		return certNotReady
	}
	if !now.Before(*expiry) {
		return certExpired
	}
	// A renewal planned for after the expiry is no renewal.
	planned := renewal != nil && renewal.Before(*expiry)
	if planned && now.After(renewal.Add(min(maxRenewalGrace, expiry.Sub(*renewal)/4))) {
		return certRenewalLate
	}
	if ready, _ := object.readyCondition(); !ready {
		return certNotReady
	}
	switch {
	case expiry.Sub(now) > window:
		return certFine
	case planned:
		return certRenews
	}
	return certExpiring
}

func certificateLineOf(object certificateObject, state string) certificateLine {
	names := object.Spec.DNSNames
	if len(names) == 0 && object.Spec.CommonName != "" {
		names = []string{object.Spec.CommonName}
	}
	line := certificateLine{
		Namespace: object.Metadata.Namespace, Name: object.Metadata.Name, State: state,
		NotAfter: object.Status.NotAfter, RenewalTime: object.Status.RenewalTime,
		Names:     append([]string{}, names[:min(len(names), maxCertificateNames)]...),
		NameCount: len(names),
		Issuer:    object.Spec.IssuerRef.Name,
	}
	if _, message := object.readyCondition(); state != certFine && state != certRenews {
		line.Message = message
	}
	return line
}

const noCertManager = "cert-manager is not installed in this cluster, or it does not serve cert-manager.io/v1."

// listCertificates answers one cluster's line on the certificates page.
//
// A cluster without cert-manager, or one whose RBAC keeps Certificates from the
// caller, answers `available: false` and why. Neither is "no certificate is
// about to expire", and neither is a refusal worth a row in the trail.
func (s *server) listCertificates(c *gin.Context) {
	user, cluster, grant, ok := s.resourceCluster(c)
	if !ok {
		return
	}
	days := defaultCertificateWindow
	if raw := strings.TrimSpace(c.Query("days")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || !slices.Contains(certificateWindows, parsed) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days must be one of 7, 14, 30, 60, 90"})
			return
		}
		days = parsed
	}
	scope, ok := s.resourceScope(c, grant)
	if !ok {
		return
	}

	scoped := len(scope.Namespaces) > 0
	unavailable := func(reason string) {
		listResponse(c, gin.H{
			"available": false, "reason": reason, "scoped": scoped, "days": days,
			"items": []certificateLine{}, "counts": gin.H{}, "total": 0,
		})
	}

	var objects []certificateObject
	for _, path := range scope.paths(resourceListPath{group: certManagerGroup, resource: "certificates"}) {
		walk, ok := walkListPages(pageFetcher(s, c, user, cluster, grant, path), "", &objects)
		if !ok {
			return
		}
		switch walk.status {
		case http.StatusNotFound:
			unavailable(noCertManager)
			return
		case http.StatusForbidden:
			unavailable(kubeErrorMessage(walk.body, walk.status))
			return
		}
		if !walk.render(c) {
			return
		}
	}

	now, window := time.Now(), time.Duration(days)*24*time.Hour
	counts := map[string]int{}
	lines := []certificateLine{}
	for _, object := range objects {
		state := certificateState(object, now, window)
		counts[state]++
		if state != certFine {
			lines = append(lines, certificateLineOf(object, state))
		}
	}
	slices.SortFunc(lines, compareCertificates)

	listResponse(c, gin.H{
		"available": true, "scoped": scoped, "days": days, "counts": counts, "total": len(objects),
		"items": lines[:min(len(lines), maxListedCertificates)],
	})
}

// compareCertificates puts the worst state first, and the nearest expiry first
// within it. One that was never issued has no expiry and leads its state.
func compareCertificates(a, b certificateLine) int {
	expiry := func(line certificateLine) int64 {
		if line.NotAfter == nil {
			return 0
		}
		return line.NotAfter.Unix()
	}
	return cmp.Or(
		cmp.Compare(certificateOrder[a.State], certificateOrder[b.State]),
		cmp.Compare(expiry(a), expiry(b)),
		cmp.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name),
	)
}

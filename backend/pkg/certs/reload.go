package certs

import (
	"crypto/tls"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// reloadInterval is how long a loaded certificate is served before the files
// are read again. A renewal replaces the files, and an operator who did that
// expects the new certificate within this window without a restart.
const reloadInterval = 5 * time.Minute

// Reloader serves a certificate pair from disk and picks up its renewal.
type Reloader struct {
	certFile, keyFile string
	logger            *slog.Logger
	// now is a field only so a test can move the clock.
	now func() time.Time

	mu     sync.RWMutex
	cached *tls.Certificate
	// checkedAt is the last attempt, not the last success: a failed one waits
	// out the interval too, or every handshake would go to the disk under the
	// write lock for as long as the files were missing.
	checkedAt time.Time
}

// NewReloader loads the pair once and refuses when it cannot: a certificate
// that is unusable at boot is a server that should not start, not one that
// fails every handshake.
func NewReloader(certFile, keyFile string, logger *slog.Logger) (*Reloader, error) {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load the certificate %s: %w", certFile, err)
	}
	return &Reloader{
		certFile: certFile, keyFile: keyFile, logger: logger,
		now: time.Now, cached: &pair, checkedAt: time.Now(),
	}, nil
}

// GetCertificate is the tls.Config callback. A pair that cannot be read — a
// renewal caught between its two files, a mount gone for a moment — keeps the
// one already being served.
func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.mu.RLock()
	cached, fresh := r.cached, r.now().Sub(r.checkedAt) < reloadInterval
	r.mu.RUnlock()
	if fresh {
		return cached, nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.now().Sub(r.checkedAt) < reloadInterval {
		// Another handshake reloaded it while this one waited.
		return r.cached, nil
	}
	r.checkedAt = r.now()

	pair, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		r.logger.Warn("could not re-read the TLS certificate; still serving the previous one",
			slog.String("certificate", r.certFile), slog.String("error", err.Error()))
		return r.cached, nil
	}
	r.cached = &pair
	return r.cached, nil
}

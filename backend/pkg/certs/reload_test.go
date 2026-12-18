package certs

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// mintPair puts a newly minted pair at the two paths.
func mintPair(t *testing.T, certFile, keyFile string) {
	t.Helper()
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if _, err := Ensure(cert, key, []string{"kubemg.example.com"}); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{cert: certFile, key: keyFile} {
		raw, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// reloaderAt is a reloader over a fresh pair whose clock the test moves.
func reloaderAt(t *testing.T) (r *Reloader, certFile, keyFile string, advance func(time.Duration)) {
	t.Helper()
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	mintPair(t, certFile, keyFile)
	r, err := NewReloader(certFile, keyFile, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	r.now = func() time.Time { return clock }
	r.checkedAt = clock
	return r, certFile, keyFile, func(d time.Duration) { clock = clock.Add(d) }
}

func served(t *testing.T, r *Reloader) []byte {
	t.Helper()
	cert, err := r.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	return cert.Certificate[0]
}

func TestAReloaderRefusesAPairItCannotLoad(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewReloader(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"), slog.Default()); err == nil {
		t.Fatal("a missing pair at boot should be refused")
	}
}

func TestARenewedCertificateIsServedAfterTheInterval(t *testing.T) {
	r, certFile, keyFile, advance := reloaderAt(t)
	before := served(t, r)
	mintPair(t, certFile, keyFile)

	if !bytes.Equal(served(t, r), before) {
		t.Fatal("the files should not be read again inside the interval")
	}
	advance(reloadInterval)
	if bytes.Equal(served(t, r), before) {
		t.Fatal("the renewed certificate should be served")
	}
}

func TestAMissingFileKeepsThePreviousCertificate(t *testing.T) {
	r, certFile, keyFile, advance := reloaderAt(t)
	before := served(t, r)
	if err := os.Remove(certFile); err != nil {
		t.Fatal(err)
	}
	advance(reloadInterval)
	if !bytes.Equal(served(t, r), before) {
		t.Fatal("the previous certificate should still be served")
	}

	// The failed attempt waits out the interval, so a handshake does not go to
	// the disk each time; then the renewal that finished is picked up.
	mintPair(t, certFile, keyFile)
	if !bytes.Equal(served(t, r), before) {
		t.Fatal("a failed read should not be retried on the next handshake")
	}
	advance(reloadInterval)
	if bytes.Equal(served(t, r), before) {
		t.Fatal("the renewed certificate should be served once it is readable")
	}
}

func TestAMismatchedPairKeepsThePreviousCertificate(t *testing.T) {
	r, certFile, _, advance := reloaderAt(t)
	before := served(t, r)
	// Only the certificate was replaced so far.
	mintPair(t, certFile, filepath.Join(t.TempDir(), "other.key"))
	advance(reloadInterval)
	if !bytes.Equal(served(t, r), before) {
		t.Fatal("half a renewal should not be served")
	}
}

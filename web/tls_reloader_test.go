package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTestCertPair(t *testing.T, dir, prefix string, serial int64) (string, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "panel-test.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPath := filepath.Join(dir, prefix+".crt")
	keyPath := filepath.Join(dir, prefix+".key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

func certSerial(t *testing.T, c *tlsCertReloader) int64 {
	t.Helper()
	got, err := c.GetCertificate(nil)
	if err != nil || got == nil || len(got.Certificate) == 0 {
		t.Fatalf("GetCertificate failed: %v", err)
	}
	parsed, err := x509.ParseCertificate(got.Certificate[0])
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	return parsed.SerialNumber.Int64()
}

func TestPanelTLSCertReloaderRotationAndResilience(t *testing.T) {
	dir := t.TempDir()
	cA, kA := writeTestCertPair(t, dir, "a", 101)
	cB, kB := writeTestCertPair(t, dir, "b", 202)
	cC, kC := writeTestCertPair(t, dir, "c", 303)

	liveCert := filepath.Join(dir, "live.crt")
	liveKey := filepath.Join(dir, "live.key")
	if err := os.Symlink(cA, liveCert); err != nil {
		t.Fatalf("symlink cert: %v", err)
	}
	if err := os.Symlink(kA, liveKey); err != nil {
		t.Fatalf("symlink key: %v", err)
	}

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	r, err := newTLSCertReloader(liveCert, liveKey)
	if err != nil {
		t.Fatalf("newTLSCertReloader: %v", err)
	}
	r.checkInterval = 10 * time.Second
	r.now = func() time.Time { return now }

	if s := certSerial(t, r); s != 101 {
		t.Fatalf("expected initial serial 101, got %d", s)
	}

	// 1. Temporary missing file -> keeps serving 101 and does NOT permanently die
	if err := os.Remove(liveCert); err != nil {
		t.Fatalf("remove: %v", err)
	}
	now = now.Add(15 * time.Second)
	if s := certSerial(t, r); s != 101 {
		t.Fatalf("expected preserved serial 101 on missing cert, got %d", s)
	}

	// 2. Temporary cert/key mismatch (cert B + key A) -> keeps serving 101
	if err := os.Symlink(cB, liveCert); err != nil {
		t.Fatalf("symlink mismatch: %v", err)
	}
	now = now.Add(15 * time.Second)
	if s := certSerial(t, r); s != 101 {
		t.Fatalf("expected preserved serial 101 on mismatch, got %d", s)
	}

	// 3. Complete key B symlink -> automatically recovers and serves 202!
	_ = os.Remove(liveKey)
	if err := os.Symlink(kB, liveKey); err != nil {
		t.Fatalf("symlink key B: %v", err)
	}
	now = now.Add(15 * time.Second)
	if s := certSerial(t, r); s != 202 {
		t.Fatalf("expected reloaded serial 202, got %d", s)
	}

	// 4. Atomic symlink switch to C -> serves 303!
	tmpC := filepath.Join(dir, "live.crt.tmp")
	tmpK := filepath.Join(dir, "live.key.tmp")
	_ = os.Symlink(cC, tmpC)
	_ = os.Symlink(kC, tmpK)
	if err := os.Rename(tmpC, liveCert); err != nil {
		t.Fatalf("rename cert: %v", err)
	}
	if err := os.Rename(tmpK, liveKey); err != nil {
		t.Fatalf("rename key: %v", err)
	}
	now = now.Add(15 * time.Second)
	if s := certSerial(t, r); s != 303 {
		t.Fatalf("expected atomic-symlink serial 303, got %d", s)
	}
}

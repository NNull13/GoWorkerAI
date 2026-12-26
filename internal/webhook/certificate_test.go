package webhook

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAuthorityVouchesOnlyForLocalNames(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ca, err := loadAuthority(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	trusted := x509.NewCertPool()
	trusted.AddCert(ca.cert)
	for name, want := range map[string]bool{
		"192.168.1.5": true, "10.0.0.1": true, "fd00::1": true, "127.0.0.1": true, "my-mac.local": true, "localhost": true,
		"8.8.8.8": false, "100.64.0.1": false, "example.com": false, "local.example.com": false,
	} {
		// Even a leaf that this daemon would never make is worth nothing.
		leaf, err := ca.leaf(name, now)
		if err != nil {
			t.Fatal(err)
		}
		_, err = leaf.Leaf.Verify(x509.VerifyOptions{Roots: trusted, DNSName: name})
		if (err == nil) != want {
			t.Errorf("%s: %v, want valid %t", name, err, want)
		}
	}
}

func TestAuthorityStaysTheSame(t *testing.T) {
	t.Parallel()
	dir, now := filepath.Join(t.TempDir(), "webhooks"), time.Now()
	load := func(at time.Time) *authority {
		t.Helper()
		ca, err := loadAuthority(dir, at)
		if err != nil {
			t.Fatal(err)
		}
		return ca
	}
	first := load(now)
	if info, err := os.Stat(filepath.Join(dir, authorityFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("file = %v, %v, want it private", info, err)
	}
	if !load(now.Add(365 * 24 * time.Hour)).cert.Equal(first.cert) {
		t.Fatal("a restart changed the certificate that the senders trust")
	}
	if load(now.Add(authorityLife)).cert.Equal(first.cert) {
		t.Fatal("an expired certificate stays")
	}

	// Its leaves are renewed before they end.
	ca := load(now.Add(authorityLife))
	renewed := func(after time.Duration) bool {
		t.Helper()
		a, errA := ca.leaf("localhost", now)
		b, errB := ca.leaf("localhost", now.Add(after))
		if errA != nil || errB != nil {
			t.Fatal(errA, errB)
		}
		return a != b
	}
	if renewed(time.Hour) || !renewed(leafLife*2/3) {
		t.Fatal("a leaf is renewed too soon or too late")
	}
	if err := os.WriteFile(filepath.Join(dir, authorityFile), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAuthority(dir, now); err == nil {
		t.Fatal("a broken file was replaced without a word")
	}
}

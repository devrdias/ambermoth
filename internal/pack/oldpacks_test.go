package pack_test

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devrdias/ambermoth/internal/pack"
)

// richLedgerID is the ledger_id of testdata/golden/rich, the ledger every
// stored old pack was made from.
const richLedgerID = "68b9e4ef-0c67-47a0-ba76-4fae6036231b"

// A pack a release wrote has to keep verifying, whatever the verifier becomes
// later. The packs in testdata/oldpacks were written by the release binaries
// themselves.
func TestOldPacksStillVerify(t *testing.T) {
	t.Parallel()
	zips, err := filepath.Glob(filepath.Join("testdata", "oldpacks", "v*.zip"))
	if err != nil || len(zips) == 0 {
		t.Fatalf("no old packs found: %v", err)
	}
	pem, err := os.ReadFile(filepath.Join(goldenDir, "rich", "roots.pem"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem)
	vo := pack.VerifyOptions{Roots: roots, Generator: "test", Clock: time.Now}
	for _, z := range zips {
		name := filepath.Base(z)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, err := pack.VerifyPack(z, vo)
			if err != nil {
				t.Fatalf("VerifyPack: %v", err)
			}
			if !r.OK() {
				t.Fatalf("no longer verifies:\n%s", strings.Join(r.Errors, "\n"))
			}
			tag := name[:strings.Index(name, "-")]
			if want := "ambermoth/" + strings.TrimPrefix(tag, "v"); r.Manifest.Generator != want {
				t.Errorf("generator = %q, want %q: the file is not from that release", r.Manifest.Generator, want)
			}
			if r.Manifest.LedgerID != richLedgerID {
				t.Errorf("ledger_id = %s, want the rich golden ledger", r.Manifest.LedgerID)
			}
			if r.Manifest.Totals.All == nil || r.Manifest.Totals.All.Calls == 0 {
				t.Error("the manifest counts no calls")
			}
		})
	}
}

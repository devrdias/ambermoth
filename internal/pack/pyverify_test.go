package pack_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const pyChecker = "../../tools/pyverify/pyverify.py"

// tools/pyverify was written from SPEC.md and PACK-FORMAT.md without the Go
// code. If it stops accepting the stored old packs, either the specs or the
// verifier moved.
func TestPyCheckerAcceptsOldPacks(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	zips, err := filepath.Glob(filepath.Join("testdata", "oldpacks", "v*.zip"))
	if err != nil || len(zips) == 0 {
		t.Fatalf("no old packs found: %v", err)
	}
	for _, z := range zips {
		if out, err := exec.Command(py, "-I", pyChecker, "pack", z).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", filepath.Base(z), err, out)
		}
	}
}

func TestPyCheckerRejectsDamagedPack(t *testing.T) {
	t.Parallel()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	zips, _ := filepath.Glob(filepath.Join("testdata", "oldpacks", "v*.zip"))
	if len(zips) == 0 {
		t.Fatal("no old packs found")
	}
	b, err := os.ReadFile(zips[0])
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(t.TempDir(), "bad.zip")
	if err := os.WriteFile(bad, b[:len(b)-40], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command(py, "-I", pyChecker, "pack", bad).Run(); err == nil {
		t.Error("a truncated pack was accepted")
	}
}

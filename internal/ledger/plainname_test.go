package ledger_test

import (
	"testing"

	"github.com/devrdias/ambermoth/internal/ledger"
)

type plainNameCase struct {
	name string
	want bool
}

func TestPlainFileName(t *testing.T) {
	t.Parallel()
	cases := []plainNameCase{
		{"7-1.tsr", true},
		{"a b.tsr", true},
		{"", false},
		{".", false},
		{"..", false},
		{"../x.tsr", false},
		{"anchors/7-1.tsr", false},
		{"/etc/passwd", false},
		{`..\x.tsr`, false},
		{"x\x00.tsr", false},
		{"trailing-slash/", false},
	}
	for _, c := range cases {
		if got := ledger.PlainFileName(c.name); got != c.want {
			t.Errorf("PlainFileName(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

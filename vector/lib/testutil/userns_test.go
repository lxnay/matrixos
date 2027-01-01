package testutil

import (
	"os"
	"testing"
)

func TestAnchoredTestRunPattern(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"TestFoo", "^TestFoo$"},
		{"TestFoo/sub", "^TestFoo$/^sub$"},
		{"TestFoo/a+b/c(1)", `^TestFoo$/^a\+b$/^c\(1\)$`},
	}
	for _, tc := range cases {
		if got := anchoredTestRunPattern(tc.in); got != tc.want {
			t.Errorf("anchoredTestRunPattern(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRunInUserNSForTest_RecursionGuardSkips(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("recursion guard only applies when non-root")
	}
	t.Setenv(testInUserNSEnv, "1")
	RunInUserNSForTest(t)
	t.Fatal("expected RunInUserNSForTest to skip when recursion guard env is set")
}

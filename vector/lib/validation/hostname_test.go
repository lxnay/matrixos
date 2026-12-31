package validation

import (
	"strings"
	"testing"
)

func TestValidateHostname(t *testing.T) {
	valid := []string{"a", "ab", "matrixos", "matrixos-htpc", "host01", strings.Repeat("a", 63)}
	for _, h := range valid {
		if err := ValidateHostname(h); err != nil {
			t.Errorf("ValidateHostname(%q) unexpected error: %v", h, err)
		}
	}
	invalid := []string{"", "-bad", "bad-", "bad_host", "a.b", "with space", strings.Repeat("a", 64)}
	for _, h := range invalid {
		if err := ValidateHostname(h); err == nil {
			t.Errorf("ValidateHostname(%q) expected error, got nil", h)
		}
	}
}

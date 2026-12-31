package validation

import (
	"fmt"
	"regexp"
)

var rfc1123LabelRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// ValidateHostname validates that hostname is a valid RFC 1123 label (max 63 chars).
func ValidateHostname(hostname string) error {
	if !rfc1123LabelRe.MatchString(hostname) {
		return fmt.Errorf("invalid hostname %q (must be a valid RFC 1123 label, max 63 chars)", hostname)
	}
	return nil
}

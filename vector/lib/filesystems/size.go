package filesystems

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ParseHumanSize converts a human-readable size string (e.g. "32G", "200M", "1T")
// to bytes. Supports K, M, G, T suffixes (case-insensitive). Without a suffix,
// the value is treated as bytes.
func ParseHumanSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty size string")
	}

	orig := s
	multiplier := int64(1)
	suffix := s[len(s)-1]
	switch suffix {
	case 'k', 'K':
		multiplier = 1024
		s = s[:len(s)-1]
	case 'm', 'M':
		multiplier = 1024 * 1024
		s = s[:len(s)-1]
	case 'g', 'G':
		multiplier = 1024 * 1024 * 1024
		s = s[:len(s)-1]
	case 't', 'T':
		multiplier = 1024 * 1024 * 1024 * 1024
		s = s[:len(s)-1]
	}

	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid size %q: %w", orig, err)
	}
	if n < 0 || n > math.MaxInt64/multiplier {
		return 0, fmt.Errorf("invalid size %q: out of range", orig)
	}
	return n * multiplier, nil
}

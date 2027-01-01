package filesystems

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Sha256Hex returns the lowercase hex-encoded SHA-256 digest of inputPath.
func Sha256Hex(inputPath string) (string, error) {
	f, err := os.Open(inputPath)
	if err != nil {
		return "", fmt.Errorf("failed to open %s: %w", inputPath, err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("failed to hash %s: %w", inputPath, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Sha256 generates a sha256sum file for a given file.
// The output format matches the sha256sum(1) utility: "<hash>  <name>\n".
// inputPath is the full path to the file to hash,
// and outputPath is where the checksum file will be written.
func Sha256(inputPath, outputPath string) error {
	sum, err := Sha256Hex(inputPath)
	if err != nil {
		return err
	}
	name := filepath.Base(inputPath)
	line := fmt.Sprintf("%s  %s\n", sum, name)
	return os.WriteFile(outputPath, []byte(line), 0644)
}

const maxSha256SidecarBytes = 64 * 1024

// VerifySha256 verifies inputPath against a sha256sum(1) sidecar file.
// It checks the first non-empty line (supporting "<hash>  <name>",
// "<hash> *<name>", or bare "<hash>") and returns an error on mismatch or
// malformed checksum files.
func VerifySha256(inputPath, sha256Path string) error {
	f, err := os.Open(sha256Path)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", sha256Path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSha256SidecarBytes+1))
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", sha256Path, err)
	}
	if len(data) > maxSha256SidecarBytes {
		return fmt.Errorf("checksum file %s exceeds %d bytes", sha256Path, maxSha256SidecarBytes)
	}
	expected := ""
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			expected = strings.ToLower(fields[0])
			break
		}
	}
	if len(expected) != sha256.Size*2 {
		return fmt.Errorf("invalid sha256 checksum in %s", sha256Path)
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return fmt.Errorf("invalid hex sha256 checksum in %s: %w", sha256Path, err)
	}
	actual, err := Sha256Hex(inputPath)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("sha256 mismatch for %s: got %s, want %s", filepath.Base(inputPath), actual, expected)
	}
	return nil
}

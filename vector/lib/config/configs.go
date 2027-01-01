// package config controls matrixOS development config files loading and config
// params reading.
package config

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

type IConfig interface {
	// Clone creates a deep copy of the config object, including all its internal state.
	Clone() IConfig

	// AddOverlay adds an overlay of config values that take precedence over the loaded config file.
	// This allows for dynamic overrides of config values without modifying the original config file.
	AddOverlay(overlay map[string][]string) error

	// GetItem retrieves the single config value associated to the provided config key.
	// If multiple values are present, it returns the last one.
	// Config keys can be of type: category.name.
	GetItem(key string) (string, error)

	// GetBool retrieves the single config value associated to the provided config key
	// and casts it to a bool value. This is a shortcut function for config values that
	// are strictly boolean.
	GetBool(key string) (bool, error)
}

// FilterEnvKey returns a copy of env with all entries for the given key removed.
func FilterEnvKey(env []string, key string) []string {
	prefix := key + "="
	filtered := make([]string, 0, len(env))
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			filtered = append(filtered, e)
		}
	}
	return filtered
}

// GetRequiredItem retrieves a non-empty config string for key.
func GetRequiredItem(cfg IConfig, key string) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("missing config parameter")
	}
	val, err := cfg.GetItem(key)
	if err != nil {
		return "", err
	}
	if val == "" {
		return "", fmt.Errorf("invalid %s", key)
	}
	return val, nil
}

// RebasePrivateRepoPath returns the path stored under key (expanded at load
// time against matrixOS.PrivateGitRepoPath) re-rooted onto newRoot, for callers
// that mount the private keys repository elsewhere (e.g. the AppImage Private
// Keys Dir). Values outside the configured private repo, or an empty newRoot,
// return the configured value unchanged.
func RebasePrivateRepoPath(cfg IConfig, key, newRoot string) (string, error) {
	val, err := GetRequiredItem(cfg, key)
	if err != nil || newRoot == "" {
		return val, err
	}
	priv, err := GetRequiredItem(cfg, "matrixOS.PrivateGitRepoPath")
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(filepath.Clean(priv), filepath.Clean(val))
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return val, nil
	}
	return filepath.Join(newRoot, rel), nil
}

// GetOptionalRootPath retrieves an optional path config value for key.
// Missing or empty values return ("", nil). Relative paths are resolved
// against matrixOS.Root.
func GetOptionalRootPath(cfg IConfig, key string) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("missing config parameter")
	}
	v, err := cfg.GetItem(key)
	if err != nil {
		return "", nil
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	if filepath.IsAbs(v) {
		return filepath.Clean(v), nil
	}
	devDir, err := GetRequiredItem(cfg, "matrixOS.Root")
	if err != nil {
		return "", err
	}
	return filepath.Join(devDir, v), nil
}

// GetParallelism retrieves a positive integer parallelism value from key.
// Defaults to 1 (sequential) if the key is missing, empty, or < 1.
func GetParallelism(cfg IConfig, key string) (int, error) {
	v, err := cfg.GetItem(key)
	if err != nil || v == "" {
		return 1, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", key, v, err)
	}
	if n < 1 {
		return 1, nil
	}
	return n, nil
}

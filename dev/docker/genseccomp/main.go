// Command genseccomp generates dev/docker/seccomp.json from a SHA-256-pinned
// upstream Moby default.json seccomp profile merged with seccomp-overlay.json.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const maxBaseBytes = 1024 * 1024

var (
	hex40Re = regexp.MustCompile(`^[0-9a-f]{40}$`)
	hex64Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
	uintRe  = regexp.MustCompile(`^[0-9]+$`)
)

type upstreamSpec struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
	Path   string `json:"path"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type overlayConfig struct {
	Upstream                *upstreamSpec   `json:"upstream"`
	DefaultAction           string          `json:"defaultAction"`
	DefaultErrnoRet         json.RawMessage `json:"defaultErrnoRet"`
	DropCapConditionalRules json.RawMessage `json:"dropCapConditionalRules"`
	Add                     json.RawMessage `json:"add"`
	Remove                  json.RawMessage `json:"remove"`
}

type archEntry struct {
	Architecture     string   `json:"architecture"`
	SubArchitectures []string `json:"subArchitectures"`
}

type syscallArg struct {
	Index    uint64  `json:"index"`
	Value    uint64  `json:"value"`
	ValueTwo *uint64 `json:"valueTwo,omitempty"`
	Op       string  `json:"op"`
}

type syscallCond struct {
	Caps      []string `json:"caps,omitempty"`
	Arches    []string `json:"arches,omitempty"`
	MinKernel string   `json:"minKernel,omitempty"`
}

type syscallRule struct {
	Names    []string     `json:"names"`
	Action   string       `json:"action"`
	Args     []syscallArg `json:"args,omitempty"`
	Comment  string       `json:"comment,omitempty"`
	Includes *syscallCond `json:"includes,omitempty"`
	Excludes *syscallCond `json:"excludes,omitempty"`
	ErrnoRet *int         `json:"errnoRet,omitempty"`
}

type seccompProfile struct {
	DefaultAction   string        `json:"defaultAction"`
	DefaultErrnoRet int           `json:"defaultErrnoRet"`
	ArchMap         []archEntry   `json:"archMap"`
	Syscalls        []syscallRule `json:"syscalls"`
}

type validatedOverlay struct {
	addSet    map[string]bool
	removeSet map[string]bool
	dropCaps  bool
	errnoRet  int
}

func defaultDockerDir() string {
	candidates := []string{
		"dev/docker",
		"..",
		".",
	}
	for _, dir := range candidates {
		if _, err := os.Stat(filepath.Join(dir, "seccomp-overlay.json")); err == nil {
			return dir
		}
	}
	return "dev/docker"
}

func loadBaseBytes(overlay *overlayConfig, basePath string) ([]byte, error) {
	var raw []byte
	if basePath != "" {
		f, err := os.Open(basePath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		raw, err = io.ReadAll(io.LimitReader(f, maxBaseBytes+1))
		if err != nil {
			return nil, err
		}
	} else {
		client := &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.URL.Scheme != "https" {
					return fmt.Errorf("refusing non-https redirect to %q", req.URL.String())
				}
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				return nil
			},
		}
		req, err := http.NewRequest(http.MethodGet, overlay.Upstream.URL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("unexpected HTTP status %s fetching %s", resp.Status, overlay.Upstream.URL)
		}
		raw, err = io.ReadAll(io.LimitReader(resp.Body, maxBaseBytes+1))
		if err != nil {
			return nil, err
		}
	}
	if len(raw) > maxBaseBytes {
		return nil, fmt.Errorf("base profile exceeds %d bytes", maxBaseBytes)
	}
	return raw, nil
}

func verifySHA256(raw []byte, expected string) error {
	sum := sha256.Sum256(raw)
	actual := hex.EncodeToString(sum[:])
	if actual != expected {
		return fmt.Errorf("upstream sha256 mismatch: expected %s, got %s", expected, actual)
	}
	return nil
}

func validateNameList(label string, items []string) (map[string]bool, error) {
	seen := make(map[string]bool, len(items))
	for _, s := range items {
		if s == "" {
			return nil, fmt.Errorf("overlay %q must contain only non-empty strings", label)
		}
		if seen[s] {
			return nil, fmt.Errorf("overlay %q must be sorted and unique (duplicate %q)", label, s)
		}
		seen[s] = true
	}
	sorted := slices.Clone(items)
	slices.Sort(sorted)
	if !slices.Equal(items, sorted) {
		return nil, fmt.Errorf("overlay %q must be sorted and unique", label)
	}
	return seen, nil
}

func parseStrictStringList(label string, raw json.RawMessage) (map[string]bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]bool{}, nil
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("overlay %q must be a list of non-empty strings, got null", label)
	}
	var items []string
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, fmt.Errorf("overlay %q must be a list of non-empty strings: %w", label, err)
	}
	return validateNameList(label, items)
}

func validateOverlay(overlay *overlayConfig) (validatedOverlay, error) {
	var vo validatedOverlay
	if overlay.Upstream == nil {
		return vo, errors.New("overlay missing 'upstream' object")
	}
	u := overlay.Upstream
	if !hex40Re.MatchString(u.Commit) {
		return vo, fmt.Errorf("invalid upstream commit SHA: %q", u.Commit)
	}
	if !hex64Re.MatchString(u.SHA256) {
		return vo, fmt.Errorf("invalid upstream sha256: %q", u.SHA256)
	}
	if !strings.HasPrefix(u.URL, "https://") || !strings.Contains(u.URL, u.Commit) {
		return vo, fmt.Errorf("upstream url must use https:// and pin commit %s: %q", u.Commit, u.URL)
	}
	if overlay.DefaultAction != "SCMP_ACT_ERRNO" {
		return vo, fmt.Errorf("overlay defaultAction must be 'SCMP_ACT_ERRNO', got %q", overlay.DefaultAction)
	}
	rawErrno := strings.TrimSpace(string(overlay.DefaultErrnoRet))
	if !uintRe.MatchString(rawErrno) {
		return vo, fmt.Errorf("overlay defaultErrnoRet must be a non-negative int: %s", rawErrno)
	}
	errnoVal, err := strconv.Atoi(rawErrno)
	if err != nil || errnoVal < 0 {
		return vo, fmt.Errorf("overlay defaultErrnoRet must be a non-negative int: %s", rawErrno)
	}
	vo.errnoRet = errnoVal
	vo.dropCaps = true
	if rawDrop := bytes.TrimSpace(overlay.DropCapConditionalRules); len(rawDrop) > 0 {
		if bytes.Equal(rawDrop, []byte("null")) {
			return vo, errors.New("overlay 'dropCapConditionalRules' must be a boolean, got null")
		}
		if err := json.Unmarshal(rawDrop, &vo.dropCaps); err != nil {
			return vo, fmt.Errorf("overlay 'dropCapConditionalRules' must be a boolean: %w", err)
		}
	}
	vo.addSet, err = parseStrictStringList("add", overlay.Add)
	if err != nil {
		return vo, err
	}
	vo.removeSet, err = parseStrictStringList("remove", overlay.Remove)
	if err != nil {
		return vo, err
	}
	var overlap []string
	for name := range vo.addSet {
		if vo.removeSet[name] {
			overlap = append(overlap, name)
		}
	}
	if len(overlap) > 0 {
		slices.Sort(overlap)
		return vo, fmt.Errorf("overlay add/remove overlap: %v", overlap)
	}
	return vo, nil
}

func isUnconditionalArgFiltered(r syscallRule) bool {
	if len(r.Args) == 0 {
		return false
	}
	if r.Includes != nil && len(r.Includes.Caps) > 0 {
		return false
	}
	if r.Excludes != nil && len(r.Excludes.Caps) > 0 {
		return false
	}
	return true
}

func isEmptyCond(c *syscallCond) bool {
	return c == nil || (len(c.Caps) == 0 && len(c.Arches) == 0 && c.MinKernel == "")
}

func buildProfile(base *seccompProfile, overlay *overlayConfig) (*seccompProfile, error) {
	vo, err := validateOverlay(overlay)
	if err != nil {
		return nil, err
	}
	if base.ArchMap == nil {
		return nil, errors.New("base profile missing 'archMap' list")
	}
	if base.Syscalls == nil {
		return nil, errors.New("base profile missing 'syscalls' list")
	}

	baseIdx := -1
	for i, r := range base.Syscalls {
		if r.Action == "SCMP_ACT_ALLOW" && len(r.Args) == 0 && isEmptyCond(r.Includes) && isEmptyCond(r.Excludes) {
			baseIdx = i
			break
		}
	}
	if baseIdx < 0 {
		return nil, errors.New("base profile has no unconditional SCMP_ACT_ALLOW rule")
	}

	argFiltered := make(map[string]bool)
	for i, r := range base.Syscalls {
		if i == baseIdx || !isUnconditionalArgFiltered(r) {
			continue
		}
		for _, n := range r.Names {
			argFiltered[n] = true
		}
	}
	var badAdd []string
	for n := range vo.addSet {
		if argFiltered[n] {
			badAdd = append(badAdd, n)
		}
	}
	if len(badAdd) > 0 {
		slices.Sort(badAdd)
		return nil, fmt.Errorf("cannot add arg-filtered syscalls unconditionally: %v", badAdd)
	}

	mergedSet := make(map[string]bool, len(base.Syscalls[baseIdx].Names)+len(vo.addSet))
	for _, n := range base.Syscalls[baseIdx].Names {
		if !vo.removeSet[n] {
			mergedSet[n] = true
		}
	}
	for n := range vo.addSet {
		mergedSet[n] = true
	}
	mergedBase := make([]string, 0, len(mergedSet))
	for n := range mergedSet {
		mergedBase = append(mergedBase, n)
	}
	slices.Sort(mergedBase)

	outRules := []syscallRule{{Names: mergedBase, Action: "SCMP_ACT_ALLOW"}}
	for i, r := range base.Syscalls {
		if i == baseIdx {
			continue
		}
		if vo.dropCaps && r.Includes != nil && len(r.Includes.Caps) > 0 {
			continue
		}
		var filtered []string
		for _, n := range r.Names {
			if !vo.addSet[n] && !vo.removeSet[n] {
				filtered = append(filtered, n)
			}
		}
		if len(filtered) == 0 {
			continue
		}
		nr := r
		nr.Names = filtered
		outRules = append(outRules, nr)
	}

	profile := &seccompProfile{
		DefaultAction:   overlay.DefaultAction,
		DefaultErrnoRet: vo.errnoRet,
		ArchMap:         base.ArchMap,
		Syscalls:        outRules,
	}
	if err := verifyProfile(profile, vo, argFiltered); err != nil {
		return nil, err
	}
	return profile, nil
}

func verifyProfile(profile *seccompProfile, vo validatedOverlay, argFiltered map[string]bool) error {
	if len(profile.Syscalls) == 0 {
		return errors.New("generated profile has no syscall rules")
	}
	baseNames := make(map[string]bool, len(profile.Syscalls[0].Names))
	for _, n := range profile.Syscalls[0].Names {
		baseNames[n] = true
	}
	var missing []string
	for n := range vo.addSet {
		if !baseNames[n] {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("missing added syscalls in base rule: %v", missing)
	}
	for _, r := range profile.Syscalls {
		for _, n := range r.Names {
			if vo.removeSet[n] {
				return fmt.Errorf("removed syscall still present in rule: %s", n)
			}
			if argFiltered[n] && len(r.Args) == 0 {
				return fmt.Errorf("arg-filtered syscall became unfiltered: %s", n)
			}
		}
		if vo.dropCaps && r.Includes != nil && len(r.Includes.Caps) > 0 {
			return errors.New("capability-conditional rule was not dropped")
		}
		if r.Action != "SCMP_ACT_ALLOW" {
			return fmt.Errorf("unexpected non-allow rule: %s", r.Action)
		}
	}
	return nil
}

func renderProfile(profile *seccompProfile) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(profile); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeAtomic(path string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".seccomp.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func run(overlayPath, outputPath, basePath string, check bool) error {
	overlayBytes, err := os.ReadFile(overlayPath)
	if err != nil {
		return err
	}
	var overlay overlayConfig
	if err := json.Unmarshal(overlayBytes, &overlay); err != nil {
		return fmt.Errorf("parse overlay %s: %w", overlayPath, err)
	}
	if _, err := validateOverlay(&overlay); err != nil {
		return err
	}
	rawBase, err := loadBaseBytes(&overlay, basePath)
	if err != nil {
		return err
	}
	if err := verifySHA256(rawBase, overlay.Upstream.SHA256); err != nil {
		return err
	}
	var base seccompProfile
	dec := json.NewDecoder(bytes.NewReader(rawBase))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&base); err != nil {
		return fmt.Errorf("parse base profile: %w", err)
	}
	profile, err := buildProfile(&base, &overlay)
	if err != nil {
		return err
	}
	rendered, err := renderProfile(profile)
	if err != nil {
		return err
	}

	if check {
		existing, err := os.ReadFile(outputPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%s does not exist", outputPath)
			}
			return err
		}
		if !bytes.Equal(existing, rendered) {
			return fmt.Errorf("%s is out of date; regenerate with go run ./dev/docker/genseccomp", outputPath)
		}
		return nil
	}
	return writeAtomic(outputPath, rendered)
}

func main() {
	dockerDir := defaultDockerDir()
	overlayPath := flag.String("overlay", filepath.Join(dockerDir, "seccomp-overlay.json"), "overlay JSON path")
	outputPath := flag.String("output", filepath.Join(dockerDir, "seccomp.json"), "output profile path")
	basePath := flag.String("base", "", "optional local Moby default.json path (skips download)")
	check := flag.Bool("check", false, "verify output matches generated profile")
	flag.Parse()

	if err := run(*overlayPath, *outputPath, *basePath, *check); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
}

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func loadJSONFile[T any](t *testing.T, path string) T {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return out
}

func TestCommittedSeccompProfile(t *testing.T) {
	profile := loadJSONFile[seccompProfile](t, "../seccomp.json")
	overlay := loadJSONFile[overlayConfig](t, "../seccomp-overlay.json")

	vo, err := validateOverlay(&overlay)
	if err != nil {
		t.Fatalf("validateOverlay failed: %v", err)
	}
	if !vo.dropCaps {
		t.Fatal("expected dropCapConditionalRules to be true")
	}
	if profile.DefaultAction != "SCMP_ACT_ERRNO" {
		t.Fatalf("defaultAction = %q, want SCMP_ACT_ERRNO", profile.DefaultAction)
	}
	if profile.DefaultErrnoRet != 38 {
		t.Fatalf("defaultErrnoRet = %d, want 38", profile.DefaultErrnoRet)
	}

	archMap := make(map[string]map[string]bool, len(profile.ArchMap))
	for _, a := range profile.ArchMap {
		set := make(map[string]bool, len(a.SubArchitectures))
		for _, sub := range a.SubArchitectures {
			set[sub] = true
		}
		archMap[a.Architecture] = set
	}
	if !archMap["SCMP_ARCH_X86_64"]["SCMP_ARCH_X86"] || !archMap["SCMP_ARCH_X86_64"]["SCMP_ARCH_X32"] || len(archMap["SCMP_ARCH_X86_64"]) != 2 {
		t.Fatalf("unexpected x86_64 subArchitectures: %v", archMap["SCMP_ARCH_X86_64"])
	}
	if !archMap["SCMP_ARCH_AARCH64"]["SCMP_ARCH_ARM"] || len(archMap["SCMP_ARCH_AARCH64"]) != 1 {
		t.Fatalf("unexpected aarch64 subArchitectures: %v", archMap["SCMP_ARCH_AARCH64"])
	}

	rules := profile.Syscalls
	if len(rules) < 2 {
		t.Fatalf("expected >= 2 syscall rules, got %d", len(rules))
	}
	for _, r := range rules {
		if r.Action != "SCMP_ACT_ALLOW" {
			t.Fatalf("unexpected non-allow rule: %+v", r)
		}
		if r.Includes != nil && len(r.Includes.Caps) > 0 {
			t.Fatalf("cap-conditional rule must be stripped: %+v", r)
		}
		for _, filtered := range []string{"personality", "socket", "socketpair"} {
			if slices.Contains(r.Names, filtered) {
				if len(r.Names) != 1 || len(r.Args) == 0 {
					t.Fatalf("%s must stay arg-filtered: %+v", filtered, r)
				}
			}
		}
	}

	mainRule := rules[0]
	if len(mainRule.Args) != 0 || mainRule.Includes != nil || mainRule.Excludes != nil || mainRule.Comment != "" || mainRule.ErrnoRet != nil {
		t.Fatalf("rules[0] must be unconditional allow: %+v", mainRule)
	}
	sortedUnique := slices.Clone(mainRule.Names)
	slices.Sort(sortedUnique)
	sortedUnique = slices.Compact(sortedUnique)
	if !slices.Equal(mainRule.Names, sortedUnique) {
		t.Fatal("allowlist names must be sorted and unique")
	}
	mainSet := make(map[string]bool, len(mainRule.Names))
	for _, n := range mainRule.Names {
		mainSet[n] = true
	}
	for n := range vo.addSet {
		if !mainSet[n] {
			t.Errorf("overlay add %q missing from rules[0]", n)
		}
	}

	required := []string{
		"clone", "clone3", "unshare",
		"mount", "umount2", "fsopen", "fsconfig", "fsmount", "fspick",
		"move_mount", "open_tree", "mount_setattr", "statmount", "listmount",
		"chroot", "prctl", "ioctl", "capget", "capset",
		"rseq", "sync", "sysinfo", "mknodat",
	}
	for _, req := range required {
		if !mainSet[req] {
			t.Errorf("missing required syscall %q", req)
		}
	}

	archPrctl := make(map[string]bool)
	persVals := make(map[uint64]bool)
	for _, r := range rules[1:] {
		if slices.Contains(r.Names, "arch_prctl") && r.Includes != nil {
			for _, arch := range r.Includes.Arches {
				archPrctl[arch] = true
			}
		}
		if slices.Contains(r.Names, "personality") {
			if len(r.Args) != 1 || r.Args[0].Index != 0 || r.Args[0].Op != "SCMP_CMP_EQ" || r.Args[0].ValueTwo != nil {
				t.Fatalf("unexpected personality rule: %+v", r)
			}
			persVals[r.Args[0].Value] = true
		}
	}
	if !archPrctl["amd64"] || !archPrctl["x32"] {
		t.Fatalf("arch_prctl arches = %v, want amd64 and x32", archPrctl)
	}
	for _, v := range []uint64{0, 8, 131072, 131080, 4294967295} {
		if !persVals[v] {
			t.Fatalf("missing personality value %d in %v", v, persVals)
		}
	}
	if len(persVals) != 5 {
		t.Fatalf("unexpected personality values: %v", persVals)
	}

	socketAllowsFamily := func(ruleName string, family uint64) bool {
		for _, r := range rules[1:] {
			if !slices.Equal(r.Names, []string{ruleName}) {
				continue
			}
			if r.Includes != nil || r.Excludes != nil || len(r.Args) != 1 || r.Args[0].Index != 0 {
				t.Fatalf("unexpected %s rule shape: %+v", ruleName, r)
			}
			arg := r.Args[0]
			switch arg.Op {
			case "SCMP_CMP_EQ":
				if family == arg.Value {
					return true
				}
			case "SCMP_CMP_LT":
				if family < arg.Value {
					return true
				}
			default:
				t.Fatalf("overly broad op on %s: %+v", ruleName, r)
			}
		}
		return false
	}
	// AF_UNIX=1, AF_INET=2, AF_INET6=10, AF_NETLINK=16
	for _, fam := range []uint64{1, 2, 10, 16} {
		if !socketAllowsFamily("socket", fam) {
			t.Errorf("socket family %d not allowed", fam)
		}
	}
	// AF_ALG=38, AF_VSOCK=40
	for _, blocked := range []uint64{38, 40} {
		if socketAllowsFamily("socket", blocked) {
			t.Errorf("socket family %d must be blocked", blocked)
		}
	}
	if !socketAllowsFamily("socketpair", 1) {
		t.Error("socketpair AF_UNIX not allowed")
	}

	allAllowed := make(map[string]bool)
	for _, r := range rules {
		for _, n := range r.Names {
			allAllowed[n] = true
		}
	}
	for n := range vo.removeSet {
		if allAllowed[n] {
			t.Errorf("overlay remove leaked: %s", n)
		}
	}
	forbidden := []string{
		"io_uring_setup", "io_uring_enter", "io_uring_register",
		"io_setup", "io_submit", "io_cancel", "io_destroy",
		"io_getevents", "io_pgetevents", "io_pgetevents_time64",
		"setns", "bpf", "userfaultfd", "perf_event_open",
		"kexec_load", "kexec_file_load",
		"init_module", "finit_module", "delete_module",
		"reboot", "swapon", "swapoff",
		"open_by_handle_at", "name_to_handle_at",
		"keyctl", "add_key", "request_key",
		"ptrace", "process_vm_readv", "process_vm_writev", "pidfd_getfd",
		"vmsplice", "modify_ldt", "syslog",
		"clock_settime", "clock_settime64", "settimeofday", "stime",
		"adjtimex", "clock_adjtime", "clock_adjtime64",
		"pivot_root", "quotactl", "quotactl_fd", "iopl", "ioperm", "acct",
		"fanotify_init", "fanotify_mark", "memfd_secret",
		"sethostname", "setdomainname", "get_mempolicy", "set_mempolicy", "mbind",
		"remap_file_pages", "process_mrelease",
	}
	for _, n := range forbidden {
		if allAllowed[n] {
			t.Errorf("forbidden syscall allowed: %s", n)
		}
	}
}

func TestGenerateMergeCheckAndErrors(t *testing.T) {
	dir := t.TempDir()
	basePath := filepath.Join(dir, "base.json")
	overlayPath := filepath.Join(dir, "overlay.json")
	outPath := filepath.Join(dir, "out.json")

	base := seccompProfile{
		DefaultAction:   "SCMP_ACT_ERRNO",
		DefaultErrnoRet: 1,
		ArchMap: []archEntry{
			{Architecture: "SCMP_ARCH_X86_64", SubArchitectures: []string{"SCMP_ARCH_X86"}},
			{Architecture: "SCMP_ARCH_LOONGARCH64", SubArchitectures: nil},
		},
		Syscalls: []syscallRule{
			{Names: []string{"write", "read", "ptrace", "vmsplice"}, Action: "SCMP_ACT_ALLOW"},
			{Names: []string{"ptrace", "futimesat"}, Action: "SCMP_ACT_ALLOW", Includes: &syscallCond{MinKernel: "4.8"}},
			{Names: []string{"modify_ldt", "arch_prctl"}, Action: "SCMP_ACT_ALLOW", Includes: &syscallCond{Arches: []string{"amd64"}}},
			{Names: []string{"personality"}, Action: "SCMP_ACT_ALLOW", Args: []syscallArg{{Index: 0, Value: 0, Op: "SCMP_CMP_EQ"}}},
			{Names: []string{"socket"}, Action: "SCMP_ACT_ALLOW", Args: []syscallArg{{Index: 0, Value: 1, Op: "SCMP_CMP_EQ"}}},
			{Names: []string{"bpf", "clone3", "unshare"}, Action: "SCMP_ACT_ALLOW", Includes: &syscallCond{Caps: []string{"CAP_SYS_ADMIN"}}},
			{Names: []string{"clone"}, Action: "SCMP_ACT_ALLOW", Args: []syscallArg{{Index: 0, Value: 1, Op: "SCMP_CMP_MASKED_EQ"}}, Excludes: &syscallCond{Caps: []string{"CAP_SYS_ADMIN"}}},
			{Names: []string{"clone3"}, Action: "SCMP_ACT_ERRNO", ErrnoRet: ptrInt(38), Excludes: &syscallCond{Caps: []string{"CAP_SYS_ADMIN"}}},
		},
	}
	rawBase, err := renderProfile(&base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(basePath, rawBase, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rawBase)
	commit := strings.Repeat("0", 40)
	overlay := overlayConfig{
		Upstream: &upstreamSpec{
			Repo:   "example/profiles",
			Commit: commit,
			Path:   "seccomp/default.json",
			URL:    "https://example.invalid/" + commit + "/default.json",
			SHA256: hex.EncodeToString(sum[:]),
		},
		DefaultAction:           "SCMP_ACT_ERRNO",
		DefaultErrnoRet:         json.RawMessage("38"),
		DropCapConditionalRules: json.RawMessage("true"),
		Add:                     json.RawMessage(`["clone","clone3","unshare"]`),
		Remove:                  json.RawMessage(`["modify_ldt","ptrace","vmsplice"]`),
	}
	writeOverlay := func(p string, ov overlayConfig) {
		b, err := json.MarshalIndent(ov, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeOverlay(overlayPath, overlay)

	if err := run(overlayPath, outPath, basePath, false); err != nil {
		t.Fatalf("generate failed: %v", err)
	}
	got := loadJSONFile[seccompProfile](t, outPath)
	if got.DefaultAction != "SCMP_ACT_ERRNO" || got.DefaultErrnoRet != 38 {
		t.Fatalf("unexpected header: %+v", got)
	}
	if !slices.Equal(got.Syscalls[0].Names, []string{"clone", "clone3", "read", "unshare", "write"}) {
		t.Fatalf("unexpected merged base names: %v", got.Syscalls[0].Names)
	}
	if len(got.Syscalls) != 5 {
		t.Fatalf("expected 5 rules, got %d: %+v", len(got.Syscalls), got.Syscalls)
	}
	if got.ArchMap[1].SubArchitectures != nil {
		t.Fatalf("expected nil subArchitectures preserved, got %v", got.ArchMap[1].SubArchitectures)
	}
	if err := run(overlayPath, outPath, basePath, true); err != nil {
		t.Fatalf("--check failed: %v", err)
	}

	// Missing output fails --check.
	if err := run(overlayPath, filepath.Join(dir, "missing.json"), basePath, true); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("expected missing file error, got %v", err)
	}

	// Drift fails --check.
	if err := os.WriteFile(outPath, append(mustRead(t, outPath), '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(overlayPath, outPath, basePath, true); err == nil || !strings.Contains(err.Error(), "out of date") {
		t.Fatalf("expected out of date error, got %v", err)
	}

	// Promoting arg-filtered syscall fails.
	badAdd := overlay
	badAdd.Add = json.RawMessage(`["clone","clone3","socket","unshare"]`)
	badAddPath := filepath.Join(dir, "bad-add.json")
	writeOverlay(badAddPath, badAdd)
	if err := run(badAddPath, outPath, basePath, false); err == nil || !strings.Contains(err.Error(), "arg-filtered") {
		t.Fatalf("expected arg-filtered error, got %v", err)
	}

	// Non-HTTPS URL, add/remove overlap, non-ERRNO action, non-int errnoRet, explicit nulls fail.
	badCases := []struct {
		name string
		mod  func(*overlayConfig)
	}{
		{"http url", func(o *overlayConfig) {
			u := *o.Upstream
			u.URL = "http://example.invalid/" + commit + "/default.json"
			o.Upstream = &u
		}},
		{"overlap", func(o *overlayConfig) {
			o.Add = json.RawMessage(`["clone"]`)
			o.Remove = json.RawMessage(`["clone"]`)
		}},
		{"bad action", func(o *overlayConfig) { o.DefaultAction = "SCMP_ACT_ALLOW" }},
		{"bool errno", func(o *overlayConfig) { o.DefaultErrnoRet = json.RawMessage("true") }},
		{"negative errno", func(o *overlayConfig) { o.DefaultErrnoRet = json.RawMessage("-1") }},
		{"null dropCaps", func(o *overlayConfig) { o.DropCapConditionalRules = json.RawMessage("null") }},
		{"null add", func(o *overlayConfig) { o.Add = json.RawMessage("null") }},
		{"null remove", func(o *overlayConfig) { o.Remove = json.RawMessage("null") }},
	}
	for _, tc := range badCases {
		ov := overlay
		tc.mod(&ov)
		p := filepath.Join(dir, tc.name+".json")
		writeOverlay(p, ov)
		if err := run(p, outPath, basePath, false); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}

	// SHA-256 mismatch fails.
	if err := os.WriteFile(basePath, append(rawBase, ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(overlayPath, outPath, basePath, false); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
}

func TestComposeSecurityPolicy(t *testing.T) {
	raw, err := os.ReadFile("../compose.yml")
	if err != nil {
		t.Fatalf("read compose.yml: %v", err)
	}
	privFalse := false
	privTrueRe := regexp.MustCompile(`(?i)^privileged:\s*true$`)
	privFalseRe := regexp.MustCompile(`(?i)^privileged:\s*false$`)
	secRe := regexp.MustCompile(`^(cap_drop|cap_add):(.*)$`)
	seccompOkRe := regexp.MustCompile(`^\s*-\s*seccomp=\./seccomp\.json\s*$`)
	seccompBadRe := regexp.MustCompile(`seccomp[:=]unconfined`)

	normCap := func(s string) string {
		s = strings.ToUpper(strings.Trim(strings.TrimSpace(s), `'"`))
		return strings.TrimPrefix(s, "CAP_")
	}

	hasSeccomp := false
	section := ""
	sectionIndent := -1
	caps := map[string]map[string]bool{"cap_drop": {}, "cap_add": {}}
	for _, rawLine := range strings.Split(string(raw), "\n") {
		if seccompOkRe.MatchString(rawLine) {
			hasSeccomp = true
		}
		if seccompBadRe.MatchString(rawLine) {
			t.Fatalf("forbidden unconfined seccomp line: %q", rawLine)
		}
		line := strings.TrimRight(strings.SplitN(rawLine, "#", 2)[0], " \t\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if privTrueRe.MatchString(trimmed) {
			t.Fatal("privileged: true is forbidden")
		}
		if privFalseRe.MatchString(trimmed) {
			privFalse = true
		}
		if m := secRe.FindStringSubmatch(trimmed); m != nil {
			section = m[1]
			sectionIndent = indent
			inline := strings.TrimSpace(m[2])
			if strings.HasPrefix(inline, "[") && strings.HasSuffix(inline, "]") {
				for _, item := range strings.Split(inline[1:len(inline)-1], ",") {
					if strings.TrimSpace(item) != "" {
						caps[section][normCap(item)] = true
					}
				}
				section = ""
			}
			continue
		}
		if section != "" {
			if indent < sectionIndent || (indent == sectionIndent && !strings.HasPrefix(trimmed, "- ")) {
				section = ""
			} else if strings.HasPrefix(trimmed, "- ") {
				caps[section][normCap(trimmed[2:])] = true
			}
		}
	}
	if !hasSeccomp {
		t.Fatal("expected seccomp=./seccomp.json in compose.yml")
	}
	if !privFalse {
		t.Fatal("expected privileged: false")
	}
	if !caps["cap_drop"]["ALL"] || len(caps["cap_drop"]) != 1 {
		t.Fatalf("cap_drop = %v, want {ALL}", caps["cap_drop"])
	}
	add := caps["cap_add"]
	if add["DAC_OVERRIDE"] {
		t.Fatalf("unexpected DAC_OVERRIDE in %v", add)
	}
	for _, req := range []string{"SETUID", "SETGID", "CHOWN", "SETPCAP"} {
		if !add[req] {
			t.Fatalf("missing required cap %s in %v", req, add)
		}
	}
	allowed := map[string]bool{"SETUID": true, "SETGID": true, "CHOWN": true, "SETPCAP": true, "SYS_ADMIN": true}
	for c := range add {
		if !allowed[c] {
			t.Fatalf("unexpected cap %s in %v", c, add)
		}
	}
}

func ptrInt(v int) *int { return &v }

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

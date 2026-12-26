package cgroups

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestEffectiveMemoryBytes(t *testing.T) {
	const gib = uint64(1024 * 1024 * 1024)
	host := 32 * gib

	t.Run("unconstrained returns host", func(t *testing.T) {
		root := t.TempDir()
		proc := filepath.Join(t.TempDir(), "cgroup")
		if err := os.WriteFile(filepath.Join(root, "memory.max"), []byte("max\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(proc, []byte("0::/\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if got := EffectiveMemoryBytes(root, proc, host); got != host {
			t.Fatalf("got %d, want %d", got, host)
		}
	})

	t.Run("missing files return host", func(t *testing.T) {
		root := t.TempDir()
		proc := filepath.Join(t.TempDir(), "missing")
		if got := EffectiveMemoryBytes(root, proc, host); got != host {
			t.Fatalf("got %d, want %d", got, host)
		}
	})

	t.Run("docker root limit visible from child session.scope", func(t *testing.T) {
		root := t.TempDir()
		scope := filepath.Join(root, "builder.slice", "session.scope")
		if err := os.MkdirAll(scope, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "memory.max"), []byte("17179869184\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scope, "memory.max"), []byte("max\n"), 0644); err != nil {
			t.Fatal(err)
		}
		proc := filepath.Join(t.TempDir(), "cgroup")
		if err := os.WriteFile(proc, []byte("0::/builder.slice/session.scope\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if got := EffectiveMemoryBytes(root, proc, host); got != 16*gib {
			t.Fatalf("got %d, want %d", got, 16*gib)
		}
	})

	t.Run("stricter child limit wins over looser parent", func(t *testing.T) {
		root := t.TempDir()
		child := filepath.Join(root, "builder.slice")
		if err := os.MkdirAll(child, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "memory.max"), []byte("25769803776\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(child, "memory.max"), []byte("8589934592\n"), 0644); err != nil {
			t.Fatal(err)
		}
		proc := filepath.Join(t.TempDir(), "cgroup")
		if err := os.WriteFile(proc, []byte("0::/builder.slice\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if got := EffectiveMemoryBytes(root, proc, host); got != 8*gib {
			t.Fatalf("got %d, want %d", got, 8*gib)
		}
	})

	t.Run("limit above host clamps to host", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "memory.max"), []byte("68719476736\n"), 0644); err != nil {
			t.Fatal(err)
		}
		proc := filepath.Join(t.TempDir(), "missing")
		if got := EffectiveMemoryBytes(root, proc, host); got != host {
			t.Fatalf("got %d, want %d", got, host)
		}
	})
}

func TestEffectiveCPUs(t *testing.T) {
	t.Run("unconstrained returns hostCPUs", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "cpu.max"), []byte("max 100000\n"), 0644); err != nil {
			t.Fatal(err)
		}
		proc := filepath.Join(t.TempDir(), "missing")
		if got := EffectiveCPUs(root, proc, 12); got != 12 {
			t.Fatalf("got %d, want 12", got)
		}
	})

	t.Run("cpu.max and cpuset take minimum", func(t *testing.T) {
		root := t.TempDir()
		scope := filepath.Join(root, "builder.slice", "session.scope")
		if err := os.MkdirAll(scope, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "cpu.max"), []byte("600000 100000\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scope, "cpuset.cpus.effective"), []byte("0,2,4-5\n"), 0644); err != nil {
			t.Fatal(err)
		}
		proc := filepath.Join(t.TempDir(), "cgroup")
		if err := os.WriteFile(proc, []byte("0::/builder.slice/session.scope\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if got := EffectiveCPUs(root, proc, 12); got != 4 {
			t.Fatalf("got %d, want 4", got)
		}
	})

	t.Run("cpuset.cpus fallback and malformed ignored", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "cpuset.cpus"), []byte("0-5\n"), 0644); err != nil {
			t.Fatal(err)
		}
		proc := filepath.Join(t.TempDir(), "missing")
		if got := EffectiveCPUs(root, proc, 12); got != 6 {
			t.Fatalf("got %d, want 6", got)
		}
		if err := os.WriteFile(filepath.Join(root, "cpuset.cpus.effective"), []byte("bad\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if got := EffectiveCPUs(root, proc, 12); got != 12 {
			t.Fatalf("malformed cpuset.cpus.effective should be ignored, got %d", got)
		}
	})

	t.Run("fractional cpu.max floors with min 1", func(t *testing.T) {
		cases := []struct {
			raw  string
			want int
		}{
			{"50000 100000", 1},
			{"150000 100000", 1},
			{"600000 100000", 6},
		}
		for _, tc := range cases {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "cpu.max"), []byte(tc.raw+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if got := EffectiveCPUs(root, filepath.Join(t.TempDir(), "missing"), 12); got != tc.want {
				t.Errorf("cpu.max=%q: got %d, want %d", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("limit above host clamps to host", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "cpu.max"), []byte("2400000 100000\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if got := EffectiveCPUs(root, filepath.Join(t.TempDir(), "missing"), 8); got != 8 {
			t.Fatalf("got %d, want 8", got)
		}
	})
}

func TestParseCPUSet(t *testing.T) {
	cases := []struct {
		raw  string
		want []int
		ok   bool
	}{
		{"4-7", []int{4, 5, 6, 7}, true},
		{"0,2,4-6,2", []int{0, 2, 4, 5, 6}, true},
		{" 3 , 1 ", []int{1, 3}, true},
		{"", nil, false},
		{"bad", nil, false},
		{"7-4", nil, false},
		{"-1", nil, false},
		{"0-100000", nil, false},
	}
	for _, tc := range cases {
		got, ok := parseCPUSet(tc.raw)
		if ok != tc.ok || !slices.Equal(got, tc.want) {
			t.Errorf("parseCPUSet(%q) = (%v, %v), want (%v, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFormatCPUSet(t *testing.T) {
	cases := []struct {
		cpus []int
		want string
	}{
		{nil, ""},
		{[]int{0}, "0-0"},
		{[]int{4, 5, 6, 7}, "4-7"},
		{[]int{0, 2}, "0,2"},
		{[]int{0, 2, 4, 5}, "0,2,4-5"},
		{[]int{0, 2, 4, 6}, "0,2,4,6"},
	}
	for _, tc := range cases {
		if got := formatCPUSet(tc.cpus); got != tc.want {
			t.Errorf("formatCPUSet(%v) = %q, want %q", tc.cpus, got, tc.want)
		}
	}
}

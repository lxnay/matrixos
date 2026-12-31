package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"matrixos/vector/lib/config"
)

//go:embed all:frontend/dist
var frontendAssets embed.FS

func runAttach(args []string) int {
	fsFlags := flag.NewFlagSet("attach", flag.ContinueOnError)
	fsFlags.SetOutput(io.Discard)
	cacheDir := fsFlags.String("cache", "", "Host cache directory storing active Stage 0 socket")
	chrootTarget := fsFlags.String("chroot", "", "Chroot or flavor name to enter via vector dev enter --skiplock")
	stage0Shell := fsFlags.Bool("stage0", false, "Attach to a login shell in the active Stage 0 VM")
	if err := fsFlags.Parse(args); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 2
	}
	if strings.TrimSpace(*cacheDir) == "" {
		*cacheDir = DefaultConfig().CacheDir
	}
	target := strings.TrimSpace(*chrootTarget)
	if *stage0Shell == (target != "") {
		fmt.Fprintln(os.Stderr, "ERROR: specify exactly one of --chroot or --stage0 for --attach")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	var err error
	if *stage0Shell {
		err = RunAttachStage0Shell(ctx, *cacheDir)
	} else {
		err = RunAttach(ctx, *cacheDir, target)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 1
	}
	return 0
}

func runHeadless(args []string) int {
	fsFlags := flag.NewFlagSet("headless", flag.ContinueOnError)
	fsFlags.SetOutput(io.Discard)
	action := fsFlags.String("action", "check", "Stage 0 action: check, build, clean, clean-chroots, list-chroots, grow-workspace, convert-qcow2, enter, shell")
	cleanTargets := fsFlags.String("clean-targets", "", "Comma-separated cleanup targets for --action=clean: chroots,releases,ostree,images,logs,host-images,host-logs,boot-cache,host-binpkgs,host-distfiles,host-downloads")
	cleanChroots := fsFlags.String("clean-chroots", "", "Optional comma-separated seed chroot directory names to remove when chroots is in --clean-targets")
	cleanImages := fsFlags.String("clean-images", "", "Optional comma-separated staged image file names to remove when images is in --clean-targets")
	chrootTarget := fsFlags.String("chroot", "", "Chroot or flavor name to enter for --action=enter")
	imagePath := fsFlags.String("image", "", "Source .img/.img.zst/.img.zstd/.img.xz/.img.gz/.img.bz2 image path for --action=convert-qcow2")
	compress := fsFlags.Bool("compress", true, "Enable QCOW2 compression for --action=convert-qcow2")
	overwrite := fsFlags.Bool("overwrite", false, "Overwrite existing QCOW2 file for --action=convert-qcow2")
	cfgPath := fsFlags.String("config", "", "Optional INI config file to load")
	outDir := fsFlags.String("out", "", "Host output directory for exported artifacts")
	cacheDir := fsFlags.String("cache", "", "Host cache directory storing workspace.img")
	localRepo := fsFlags.String("local-repo", "", "Optional local matrixOS git repo to share read-only")
	privKeys := fsFlags.String("private-keys", "", "Optional local private/ keys dir to share read-only")
	customDir := fsFlags.String("custom-dir", "", "Optional host custom profile dir (--custom-dir) to share read-only")
	memGiB := fsFlags.Int("mem", 0, "Stage 0 RAM in GiB")
	cpus := fsFlags.Int("cpus", 0, "Stage 0 vCPU count")
	diskGiB := fsFlags.Int("disk-gib", 0, "Sparse workspace.img size in GiB")
	diskCache := fsFlags.String("disk-cache", "", "Stage 0 workspace.img QEMU cache mode: writeback (safe default) or unsafe (faster, skips host fsync)")
	seederFsSync := fsFlags.Bool("seeder-fs-sync", false, "Run sync syscalls inside ephemeral seeder chroots (default false uses seccomp no-op with final syncfs barrier)")
	noKVM := fsFlags.Bool("no-kvm", false, "Force TCG emulation instead of KVM")

	if err := fsFlags.Parse(args); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 2
	}
	seen := make(map[string]bool)
	fsFlags.Visit(func(f *flag.Flag) { seen[f.Name] = true })

	var cfg BuilderConfig
	explicitGpg := false
	if *cfgPath != "" {
		loaded, err := LoadConfig(*cfgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			return 2
		}
		if raw, err := config.LoadConfig(*cfgPath); err == nil && raw["Ostree"]["Gpg"] != "" {
			explicitGpg = true
		}
		cfg = loaded
	} else {
		cfg = DefaultConfig()
	}
	if *outDir != "" {
		cfg.OutputDir = *outDir
	}
	if *cacheDir != "" {
		cfg.CacheDir = *cacheDir
	}
	if *localRepo != "" {
		cfg.LocalRepoPath = *localRepo
	}
	if seen["custom-dir"] {
		cfg.CustomDir = *customDir
	}
	if seen["private-keys"] {
		cfg.PrivateKeysDir = *privKeys
		if *privKeys == "" && !explicitGpg {
			cfg.EnableGpg = false
		}
	}
	if *memGiB < 0 || *cpus < 0 || *diskGiB < 0 {
		fmt.Fprintln(os.Stderr, "ERROR: --mem, --cpus, and --disk-gib must be non-negative")
		return 2
	}
	if seen["disk-gib"] && *diskGiB <= 0 {
		fmt.Fprintln(os.Stderr, "ERROR: --disk-gib must be positive")
		return 2
	}
	if *memGiB > 0 {
		cfg.VMMemoryGiB = *memGiB
	}
	if *cpus > 0 {
		cfg.VMCPUs = *cpus
	}
	if *diskGiB > 0 {
		cfg.DiskSizeGiB = *diskGiB
	}
	if seen["disk-cache"] {
		mode, err := normalizeDiskCacheMode(*diskCache)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			return 2
		}
		cfg.DiskCacheMode = mode
	}
	if seen["seeder-fs-sync"] {
		cfg.SeederFsSync = *seederFsSync
	}
	if *noKVM {
		cfg.UseKVM = false
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	if *action != "clean" && *action != "clean-chroots" && strings.TrimSpace(*cleanTargets) != "" {
		fmt.Fprintln(os.Stderr, "ERROR: --clean-targets is only valid with --action=clean")
		return 2
	}
	if *action != "clean" && seen["clean-chroots"] {
		fmt.Fprintln(os.Stderr, "ERROR: --clean-chroots is only valid with --action=clean")
		return 2
	}
	if *action != "clean" && seen["clean-images"] {
		fmt.Fprintln(os.Stderr, "ERROR: --clean-images is only valid with --action=clean")
		return 2
	}
	if *action == "grow-workspace" && !seen["disk-gib"] && strings.TrimSpace(*cfgPath) == "" {
		fmt.Fprintln(os.Stderr, "ERROR: --disk-gib or --config is required for --action=grow-workspace")
		return 2
	}
	if *action != "enter" && strings.TrimSpace(*chrootTarget) != "" {
		fmt.Fprintln(os.Stderr, "ERROR: --chroot is only valid with --action=enter")
		return 2
	}
	if *action != "convert-qcow2" && (seen["image"] || seen["compress"] || seen["overwrite"]) {
		fmt.Fprintln(os.Stderr, "ERROR: --image, --compress, and --overwrite are only valid with --action=convert-qcow2")
		return 2
	}
	if *action == "convert-qcow2" {
		if strings.TrimSpace(*imagePath) == "" {
			fmt.Fprintln(os.Stderr, "ERROR: --image is required for --action=convert-qcow2")
			return 2
		}
		out := ""
		if seen["out"] {
			out = *outDir
		}
		conv := NewConvertRunner(ResolveAssets())
		res := conv.Run(ctx, ConvertOptions{
			ImagePath: strings.TrimSpace(*imagePath),
			OutputDir: out,
			CacheDir:  cfg.CacheDir,
			Compress:  *compress,
			Overwrite: *overwrite,
		}, func(line string) {
			fmt.Println(line)
		})
		if res.Cancelled {
			fmt.Fprintln(os.Stderr, "CANCELLED: QCOW2 conversion cancelled")
			return 130
		}
		if !res.Success {
			if res.Error != "" {
				fmt.Fprintf(os.Stderr, "ERROR: %s\n", res.Error)
			}
			return 1
		}
		fmt.Printf("OK: converted %s -> %s (%s) in %s\n", res.SourcePath, res.OutputPath, res.SizeHuman, res.Duration)
		return 0
	}
	runner := NewStage0Runner(ResolveAssets())
	if *action == "enter" {
		if strings.TrimSpace(*chrootTarget) == "" {
			fmt.Fprintln(os.Stderr, "ERROR: --chroot is required for --action=enter")
			return 2
		}
		if err := runner.RunInteractiveEnter(ctx, cfg, strings.TrimSpace(*chrootTarget)); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			return 1
		}
		return 0
	}
	if *action == "shell" {
		if err := runner.RunInteractiveStage0Shell(ctx, cfg); err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			return 1
		}
		return 0
	}
	if *action == "clean" || *action == "clean-chroots" {
		var targets []string
		if *action == "clean-chroots" {
			if strings.TrimSpace(*cleanTargets) != "" {
				fmt.Fprintln(os.Stderr, "ERROR: --clean-targets cannot be used with --action=clean-chroots; use --action=clean")
				return 2
			}
			targets = []string{"chroots"}
		} else {
			raw := strings.TrimSpace(*cleanTargets)
			if raw == "" {
				fmt.Fprintln(os.Stderr, "ERROR: --clean-targets is required for --action=clean")
				return 2
			}
			targets = strings.Split(raw, ",")
			if seen["clean-chroots"] {
				rawChroots := strings.TrimSpace(*cleanChroots)
				if rawChroots == "" {
					fmt.Fprintln(os.Stderr, "ERROR: --clean-chroots cannot be empty")
					return 2
				}
				cfg.CleanChroots = strings.Split(rawChroots, ",")
			}
			if seen["clean-images"] {
				rawImages := strings.TrimSpace(*cleanImages)
				if rawImages == "" {
					fmt.Fprintln(os.Stderr, "ERROR: --clean-images cannot be empty")
					return 2
				}
				cfg.CleanImages = strings.Split(rawImages, ",")
			}
		}
		res := runner.RunClean(ctx, cfg, targets, func(line string) {
			fmt.Println(line)
		})
		if !res.Success {
			if res.Error != "" {
				fmt.Fprintf(os.Stderr, "ERROR: %s\n", res.Error)
			}
			return 1
		}
		fmt.Printf("OK: clean completed in %s (targets: %s, host files removed: %d)\n", res.Duration, strings.Join(res.Targets, ","), res.RemovedFiles)
		return 0
	}

	if *action == "build" {
		if conflict, err := CheckCompileFlagsConflict(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "[warn] Failed to check compile settings state: %v\n", err)
		} else if conflict.HasConflict {
			fmt.Fprintf(os.Stderr, "[warn] Compile settings changed (%s) vs existing artifacts; wipe workspace.img (and run --action=clean --clean-targets=host-binpkgs if signed) to rebuild cleanly.\n", strings.Join(conflict.ChangedFields, ", "))
		}
	}

	res := runner.Run(ctx, *action, cfg, func(line string) {
		fmt.Println(line)
	})
	if !res.Success {
		if res.Error != "" {
			fmt.Fprintf(os.Stderr, "ERROR: %s\n", res.Error)
		}
		if res.ExitCode == 0 {
			return 1
		}
		return res.ExitCode
	}
	if *action == "list-chroots" {
		for _, e := range LoadChrootsCache(cfg.CacheDir) {
			if e.Status != "" {
				fmt.Printf("%s (%s)\n", e.Name, e.Status)
			} else {
				fmt.Println(e.Name)
			}
		}
		return 0
	}
	if *action == "grow-workspace" {
		u := InspectCleanupUsage(cfg.CacheDir, cfg.OutputDir, cfg.LocalRepoPath)
		giB := float64(bytesPerGiB)
		prefix := ""
		if !u.WorkspaceFreeExact {
			prefix = "~"
		}
		fmt.Printf("OK: workspace grown in %s (virtual: %.1f GiB, fs total: %.1f GiB, free: %s%.1f GiB)\n",
			res.Duration, float64(u.WorkspaceVirtual)/giB, float64(u.WorkspaceTotal)/giB, prefix, float64(u.WorkspaceFree)/giB)
		return 0
	}
	fmt.Printf("OK: %s completed in %s (output: %s)\n", res.Action, res.Duration, res.OutputDir)
	return 0
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--attach" {
		os.Exit(runAttach(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "--headless" {
		os.Exit(runHeadless(os.Args[2:]))
	}

	app := NewApp()
	distFS, err := fs.Sub(frontendAssets, "frontend/dist")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: failed to load embedded UI: %v\n", err)
		os.Exit(1)
	}
	releaseSIGUSR1ForWebKit()

	err = wails.Run(&options.App{
		Title:                    "matrixOS Builder",
		Width:                    1480,
		Height:                   1000,
		MinWidth:                 980,
		MinHeight:                680,
		EnableDefaultContextMenu: true,
		AssetServer: &assetserver.Options{
			Assets: distFS,
		},
		BackgroundColour: &options.RGBA{R: 11, G: 18, B: 32, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind: []any{
			app,
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		os.Exit(1)
	}
}

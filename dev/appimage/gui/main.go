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
	"syscall"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var frontendAssets embed.FS

func runHeadless(args []string) int {
	fsFlags := flag.NewFlagSet("headless", flag.ContinueOnError)
	fsFlags.SetOutput(io.Discard)
	action := fsFlags.String("action", "check", "Stage 0 action: check, build, clean-chroots")
	cfgPath := fsFlags.String("config", "", "Optional INI config file to load")
	outDir := fsFlags.String("out", "", "Host output directory for exported artifacts")
	cacheDir := fsFlags.String("cache", "", "Host cache directory storing workspace.img")
	localRepo := fsFlags.String("local-repo", "", "Optional local matrixOS git repo to share read-only")
	privKeys := fsFlags.String("private-keys", "", "Optional local private/ keys dir to share read-only")
	memGiB := fsFlags.Int("mem", 0, "Stage 0 RAM in GiB")
	cpus := fsFlags.Int("cpus", 0, "Stage 0 vCPU count")
	diskGiB := fsFlags.Int("disk-gib", 0, "Sparse workspace.img size in GiB")
	noKVM := fsFlags.Bool("no-kvm", false, "Force TCG emulation instead of KVM")

	if err := fsFlags.Parse(args); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
		return 2
	}

	cfg := DefaultConfig()
	if *cfgPath != "" {
		loaded, err := LoadConfig(*cfgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			return 2
		}
		cfg = loaded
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
	if *privKeys != "" {
		cfg.PrivateKeysDir = *privKeys
	}
	if *memGiB < 0 || *cpus < 0 || *diskGiB < 0 {
		fmt.Fprintln(os.Stderr, "ERROR: --mem, --cpus, and --disk-gib must be non-negative")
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
	if *noKVM {
		cfg.UseKVM = false
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runner := NewStage0Runner(ResolveAssets())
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
	fmt.Printf("OK: %s completed in %s (output: %s)\n", res.Action, res.Duration, res.OutputDir)
	return 0
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--headless" {
		os.Exit(runHeadless(os.Args[2:]))
	}

	app := NewApp()
	distFS, err := fs.Sub(frontendAssets, "frontend/dist")
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: failed to load embedded UI: %v\n", err)
		os.Exit(1)
	}
	err = wails.Run(&options.App{
		Title:     "matrixOS Builder",
		Width:     1280,
		Height:    820,
		MinWidth:  980,
		MinHeight: 680,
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

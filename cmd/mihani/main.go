package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/SSNamahsos/Mihani-Code/internal/config"
	"github.com/SSNamahsos/Mihani-Code/internal/session"
	"github.com/SSNamahsos/Mihani-Code/internal/ui"
	"github.com/SSNamahsos/Mihani-Code/internal/update"
)

// version is overridden at build time with -ldflags "-X main.version=..."
var version = "v1.6.2"

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func main() {
	var (
		printMode    = flag.Bool("p", false, "print mode: run one prompt headlessly, print the answer, exit")
		continueFlag = flag.Bool("c", false, "continue the most recent session in this workspace")
		resumeID     = flag.String("r", "", "resume a session by id")
		model        = flag.String("model", "", "override the model for this run")
		provider     = flag.String("provider", "", "override the provider for this run")
		yes          = flag.Bool("y", false, "auto-approve tool use (print mode only)")
		showVer      = flag.Bool("version", false, "print version and exit")
	)
	var imageFlags multiFlag
	flag.Var(&imageFlags, "image", "attach an image file in -p mode (may be repeated)")
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "mihani — terminal coding agent\n\nUsage:\n  mihani [flags] [initial prompt]\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if *showVer {
		fmt.Println("mihani", version)
		return
	}

	// Record unrecoverable crashes in ~/.mihani/crash.log; the terminal dump is gone by morning.
	if f := installCrashLog(); f != nil {
		defer f.Close()
	}

	// Clear a pre-update binary left behind by an interrupted in-place swap.
	update.CleanupStale()

	cfg, err := config.Load()
	if err != nil {
		fail(err)
	}
	if *provider != "" {
		if _, ok := cfg.Providers[*provider]; !ok {
			fail(fmt.Errorf("unknown provider %q — try /providers inside mihani", *provider))
		}
		cfg.CurrentProvider = *provider
		if *model == "" {
			// Follow the provider: keep the current model only when the new
			// provider actually offers it, otherwise use that provider's own
			// selection. Without this, `-provider mihani` after using Mihani
			// Pro still sent the Pro model to the Cloud endpoint and every
			// turn died with model_not_found.
			if m := cfg.ModelFor(*provider); m != "" {
				cfg.CurrentModel = m
			}
		}
	}
	if *model != "" {
		cfg.CurrentModel = *model
	}
	// Start each folder on the model last used there, unless this run named one.
	if *model == "" && *provider == "" {
		if cwd, err := os.Getwd(); err == nil {
			applyWorkspaceModel(&cfg, cwd)
		}
	}
	if *yes {
		cfg.AutoConfirm = true
	}

	prompt := strings.Join(flag.Args(), " ")

	switch {
	case *printMode:
		if prompt == "" && len(imageFlags) == 0 {
			fail(errors.New("-p requires a prompt or -image, e.g. mihani -p \"summarize this repo\""))
		}
		if err := ui.RunPrint(cfg, prompt, imageFlags...); err != nil {
			fail(err)
		}
	case *continueFlag && *resumeID != "":
		fail(errors.New("use either -c or -r, not both"))
	case *continueFlag:
		cwd, err := os.Getwd()
		if err != nil {
			fail(err)
		}
		rec, err := session.LatestForWorkspace(cwd)
		if err != nil {
			fail(err)
		}
		if err := ui.Run(cfg, version, rec.ID, prompt); err != nil {
			fail(err)
		}
	case *resumeID != "":
		if err := ui.Run(cfg, version, *resumeID, prompt); err != nil {
			fail(err)
		}
	default:
		if err := ui.Run(cfg, version, "", prompt); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "mihani: "+err.Error())
	os.Exit(1)
}

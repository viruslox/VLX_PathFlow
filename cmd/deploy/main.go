package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/viruslox/vlx_pathflow/internal/install"
)

func main() {
	opts := install.DefaultDeployOptions()

	checkFlag := flag.Bool("check", false, "Run read-only environment and inconsistency doctor without modifying anything")
	doctorFlag := flag.Bool("doctor", false, "Alias for --check")
	yesFlag := flag.Bool("yes", false, "Auto-confirm install/update prompts")
	yFlag := flag.Bool("y", false, "Alias for --yes")
	noStartFlag := flag.Bool("no-start", false, "Do not start services after install/update")
	baseDirFlag := flag.String("base-dir", opts.BaseDir, "Target installation directory")

	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage (as root): /home/<user>/Projects/VLX_PathFlow/deploy [options]\n\n")
		fmt.Fprintf(os.Stderr, "Unified installer, updater, and environment doctor for VLX_PathFlow.\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	opts.CheckOnly = *checkFlag || *doctorFlag
	opts.AutoYes = *yesFlag || *yFlag
	opts.NoStart = *noStartFlag
	opts.BaseDir = *baseDirFlag

	if err := install.RunDeploy(opts); err != nil {
		fmt.Fprintf(os.Stderr, "\nDeploy failed: %v\n", err)
		os.Exit(1)
	}
}

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"xbox-code-tool/internal/runner"
	"xbox-code-tool/internal/util"
)

func main() {
	threads := flag.Int("threads", 20, "number of concurrent workers")
	minDelay := flag.Float64("min-delay", 0.3, "minimum delay in seconds between code checks")
	maxDelay := flag.Float64("max-delay", 0.8, "maximum delay in seconds between code checks")
	verbose := flag.Bool("verbose", false, "enable debug logging")
	flag.Parse()

	if *verbose {
		os.Setenv("XBOX_DEBUG", "1")
	}

	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to get working directory: %v\n", err)
		os.Exit(1)
	}

	runDir, err := util.CreateRunDir(filepath.Join(root, "results"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create run directory: %v\n", err)
		os.Exit(1)
	}

	cfg := runner.Config{
		Root:     root,
		RunDir:   runDir,
		Threads:  *threads,
		Keyword:  "code",
		MinDelay: *minDelay,
		MaxDelay: *maxDelay,
	}

	if err := runner.Run(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
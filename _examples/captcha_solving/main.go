package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	// replace with your own project name
	"captcha_solving/captcha_solving"
)

func main() {
	// the scenario to run, e.g. go run . recaptcha-v2
	if len(os.Args) < 2 || !slices.Contains(captcha_solving.Scenarios(), os.Args[1]) {
		fmt.Fprintf(os.Stderr, "usage: go run . <scenario>, one of %s\n", strings.Join(captcha_solving.Scenarios(), ", "))
		os.Exit(2)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// start spider
	spider, err := captcha_solving.New(ctx, os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ Failed to create spider: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("🕷️  GoScrapy spider is running. Press Ctrl+C to stop.")

	// wait for completion
	// By default autoExit is set to false, which means the engine will shut down
	// automatically when all work is finished.
	// If you want the engine to continue running indefinitely (e.g., if it's
	// accepting jobs from an external source), don't pass true to Wait().
	if err := spider.Wait(true); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "❌ Engine finished with error: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("✨ Engine finished successfully.")
}

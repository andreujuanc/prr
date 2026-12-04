package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"charm.land/lipgloss/v2"

	"github.com/andreujuanc/prr/internal/update"
	"github.com/andreujuanc/prr/internal/version"
)

// runUpdate is `prr update [--check] [--force]`.
func runUpdate(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := updateCmd(ctx, update.New(), args, os.Stdout, os.Stderr); err != nil {
		printError(err)
		os.Exit(1)
	}
}

// updateCmd replaces the running prr with the latest release when it is
// newer (update.Updater.Install checks the release's signature and
// checksum first). --check only reports; --force also replaces a dev
// build, or reinstalls the same version (it never downgrades).
func updateCmd(ctx context.Context, u *update.Updater, args []string, stdout, stderr io.Writer) error {
	var check, force bool
	for _, arg := range args {
		switch arg {
		case "--check":
			check = true
		case "--force":
			force = true
		case "--help", "-h":
			printUpdateUsage(stderr)
			return nil
		default:
			return fmt.Errorf("prr update: unknown argument %q\nusage: prr update [--check] [--force]", arg)
		}
	}
	if !update.Supported() {
		return fmt.Errorf("prr update: releases are built for Linux only (this is %s/%s)", runtime.GOOS, runtime.GOARCH)
	}
	cur := version.Current()
	rel, err := u.Latest(ctx)
	if err != nil {
		return err
	}
	newer := version.Newer(cur, rel.Tag)
	if check {
		switch {
		case newer:
			fmt.Fprintf(stdout, "prr %s → %s available: prr update\n", cur, rel.Tag)
		case cur == version.Dev:
			fmt.Fprintf(stdout, "prr %s (a local build); latest release %s\n", version.String(), rel.Tag)
		default:
			fmt.Fprintf(stdout, "prr %s is up to date\n", cur)
		}
		return nil
	}
	if !newer && !force {
		if cur == version.Dev {
			return fmt.Errorf("this prr is a local build (%s); prr update --force replaces it with release %s", version.String(), rel.Tag)
		}
		fmt.Fprintf(stdout, "prr %s is up to date\n", cur)
		return nil
	}
	if version.Newer(rel.Tag, cur) {
		// --force reinstalls, it does not downgrade.
		return fmt.Errorf("the latest release %s is older than this prr %s", rel.Tag, cur)
	}
	target, err := update.Target()
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "downloading prr %s …\n", rel.Tag)
	if err := u.Install(ctx, rel, target); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%w\n(re-run with permission to write %s, e.g. with sudo)", err, target)
		}
		return err
	}
	fmt.Fprintf(stdout, "updated %s: %s → %s\n", target, cur, rel.Tag)
	return nil
}

func printUpdateUsage(w io.Writer) {
	logo := lipgloss.NewStyle().Foreground(lipgloss.Color("#89B4FA")).Bold(true)
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("#7F849C"))

	fmt.Fprintf(w, "\n  %s %s  %s\n\n",
		logo.Render("prr update"),
		dim.Render(version.Current()),
		dim.Render("— install the latest release"))
	fmt.Fprintf(w, "  %s  prr update [flags]\n\n",
		dim.Render("Usage:"))
	fmt.Fprintf(w, "  Replaces this prr binary with the latest GitHub release, once the\n")
	fmt.Fprintf(w, "  release's SHA256SUMS.sig checks out with the release key built into\n")
	fmt.Fprintf(w, "  prr and the binary's checksum is the signed one.\n\n")
	fmt.Fprintf(w, "  %s\n", dim.Render("Flags:"))
	fmt.Fprintf(w, "    --check              Only report whether a newer release exists\n")
	fmt.Fprintf(w, "    --force              Install even over a local (dev) build or the same version\n\n")
	fmt.Fprintf(w, "  The TUI checks for a newer release in the background (at most every 6h)\n")
	fmt.Fprintf(w, "  and shows it in its header; %s=off turns that off.\n\n", update.CheckVar)
}

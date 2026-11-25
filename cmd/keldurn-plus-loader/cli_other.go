//go:build !windows

package main

// Terminal front end, used to test the loader on Linux against a local or the real server.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"

	"keldurn-plus-loader/internal/update"
)

func main() {
	root := flag.String("root", "", "install folder (default: the folder of this executable)")
	noLaunch := flag.Bool("no-launch", false, "only update, do not start the game")
	selfUpdate := flag.Bool("self-update", false, "also replace this executable from the loader component")
	flag.Parse()

	self, err := selfPath()
	if err != nil {
		fail(err)
	}
	update.CleanupOldSelf(self)
	if *root == "" {
		*root = filepath.Dir(self)
	}
	if !*selfUpdate {
		self = ""
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	last := update.Stage(-1)
	opt, err := syncOptions(*root, self, func(p update.Progress) {
		if p.Stage != last {
			last = p.Stage
			fmt.Println("\n" + []string{"checking", "downloading", "installing"}[p.Stage])
		}
		if p.Stage == update.StageDownloading && p.Total > 0 {
			fmt.Printf("\r  %s / %s MB  %-60.60s", humanMB(p.Done), humanMB(p.Total), p.File)
		}
	})
	if err != nil {
		fail(err)
	}
	res, err := update.Sync(ctx, opt)
	fmt.Println()
	if err != nil {
		fail(err)
	}
	fmt.Printf("updated %d, removed %d, loader updated %v, versions %v\n",
		len(res.Updated), len(res.Removed), res.LoaderUpdated, res.State.Versions)
	if *noLaunch {
		return
	}
	cmd, err := gameCommand(*root, res.State)
	if errors.Is(err, errNeedData) {
		fail(fmt.Errorf("%w; put it next to the loader or set data_dir in %s", err, filepath.Join(*root, update.StateDir, "state.json")))
	}
	if err != nil {
		fail(err)
	}
	if err := startGame(*root, cmd); err != nil {
		fail(err)
	}
	fmt.Println("started", cmd.Path)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "keldurn-plus-loader:", err)
	os.Exit(1)
}

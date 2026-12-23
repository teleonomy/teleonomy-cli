package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// noticeUpdate tells a person at a terminal, at most once a day, that a newer
// release is out. Whatever goes wrong here is not the person's concern. A
// prerelease, such as 0.3.0-rc.1, is newer than the newest release.
func (c *cli) noticeUpdate() {
	if !fullRelease() || !c.isTerminal(c.errw) {
		return
	}
	if at, err := os.Stat(c.updateStamp()); err == nil && time.Since(at.ModTime()) < 24*time.Hour {
		return
	}
	// Before asking, so that being offline does not slow down every command.
	if !c.stampUpdateCheck() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if latest, err := c.latestRelease(ctx); err == nil && latest != version {
		fmt.Fprintf(c.errw, "\nteleonomy %s is out, and this is %s. To update: teleonomy update\n", latest, version)
	}
}

// updateStamp is the file whose time is when the CLI last asked for the newest release.
func (c *cli) updateStamp() string { return filepath.Join(c.dir, "update-check") }

func (c *cli) stampUpdateCheck() bool {
	return os.MkdirAll(c.dir, 0o700) == nil && os.WriteFile(c.updateStamp(), nil, 0o600) == nil
}

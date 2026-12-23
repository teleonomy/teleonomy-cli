package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// releasesURL is where the install script takes the CLI from too.
const releasesURL = "https://github.com/teleonomy/teleonomy-cli/releases"

// built is the version of a program built from source, not by a release.
const built = "dev"

// update puts the newest release in the place of the running program.
func (c *cli) update(_ []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// The file itself, not a link to it.
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	return c.updateFile(exe)
}

// updateFile replaces the program at exe with the newest release, checked
// against the release's SHA-256 sums as the install script does.
func (c *cli) updateFile(exe string) error {
	if version == built {
		return errors.New("this copy did not come from a release, so there is nothing to update it to")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	latest, err := c.latestRelease(ctx)
	if err != nil {
		return err
	}
	c.stampUpdateCheck()
	if latest == version {
		fmt.Fprintf(c.out, "teleonomy %s is the newest release.\n", version)
		return nil
	}
	name := "teleonomy-" + runtime.GOOS + "-" + runtime.GOARCH
	from := c.releases + "/download/v" + latest + "/"
	sums, err := c.download(ctx, from+"checksums.txt")
	if err != nil {
		return err
	}
	program, err := c.download(ctx, from+name)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(program)
	if want := sumOf(string(sums), name); want != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("the download is not %s %s: its SHA-256 is not the one the release gives", name, latest)
	}
	if err := replaceFile(exe, program); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Updated teleonomy from %s to %s.\n", version, latest)
	return nil
}

// latestRelease is the newest release's version, such as 0.1.2: GitHub
// redirects /latest to the release, whose address ends in its tag.
func (c *cli) latestRelease(ctx context.Context) (string, error) {
	res, err := c.fetch(ctx, http.MethodHead, c.releases+"/latest")
	if err != nil {
		return "", err
	}
	_ = res.Body.Close()
	at := res.Request.URL.Path
	if !strings.Contains(at, "/tag/v") {
		return "", fmt.Errorf("could not find the newest release at %s", c.releases)
	}
	return strings.TrimPrefix(path.Base(at), "v"), nil
}

func (c *cli) download(ctx context.Context, url string) ([]byte, error) {
	res, err := c.fetch(ctx, http.MethodGet, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	return io.ReadAll(res.Body)
}

// fetch leaves the time limit to ctx: c.http's is for API calls, too short for a program.
func (c *cli) fetch(ctx context.Context, method, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := (&http.Client{Transport: c.http.Transport}).Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("%s: %s", url, res.Status)
	}
	return res, nil
}

// sumOf finds a file's sum among lines as sha256sum writes them.
func sumOf(sums, name string) string {
	for line := range strings.Lines(sums) {
		if f := strings.Fields(line); len(f) == 2 && f[1] == name {
			return f[0]
		}
	}
	return ""
}

// replaceFile swaps the program in one step, so that a cut download or a full
// disk leaves the old one working.
func replaceFile(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".teleonomy-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), 0o755); err != nil { //nolint:gosec // G302: a program everyone on the computer may run
		return err
	}
	return os.Rename(f.Name(), name)
}

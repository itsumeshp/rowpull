// Package update finds out whether a newer release of rowpull exists. It never
// installs anything.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// LatestURL redirects to the page of the latest release.
	LatestURL = "https://github.com/itsumeshp/rowpull/releases/latest"
	// OffVariable switches the automatic check off.
	OffVariable = "ROWPULL_NO_UPDATE_CHECK"

	goInstall = "go install github.com/itsumeshp/rowpull/cmd/rowpull@latest"
	tagPath   = "/releases/tag/"
	interval  = 24 * time.Hour
	timeout   = 5 * time.Second
	grace     = time.Second // How long a finished command waits for the answer.
)

// Checker compares the running version with the latest release.
type Checker struct {
	Version string // The running version. Anything but vX.Y.Z is never outdated.
	Go      bool   // Installed with 'go install', and not from a release archive.
	URL     string
	Cache   string // The file that remembers the last answer.
}

// CacheFile returns the usual place of the cache, or "" if there is none.
func CacheFile() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "rowpull", "update.json")
}

type cache struct {
	Checked time.Time `json:"checked"`
	Latest  string    `json:"latest"`
}

// Start looks for a newer release while the command runs. It asks the network at
// most once a day. The returned function gives the notice, or "" if there is
// nothing to say. Problems stay silent, because nobody asked for this check.
func (c Checker) Start(ctx context.Context) (notice func() string) {
	if _, ok := parse(c.Version); !ok || c.Cache == "" {
		return func() string { return "" }
	}
	known := c.read()
	age := time.Since(known.Checked)
	if age >= 0 && age < interval {
		return func() string { return c.notice(known.Latest) }
	}
	// Remember the attempt first. Without a network, or without a place to
	// remember it, every command would wait again.
	if c.write(cache{time.Now(), known.Latest}) != nil {
		return func() string { return c.notice(known.Latest) }
	}
	found := make(chan string, 1)
	go func() {
		latest, err := c.latest(ctx)
		if err != nil {
			latest = known.Latest
		}
		found <- latest
	}()
	return func() string {
		select {
		case latest := <-found:
			_ = c.write(cache{time.Now(), latest})
			return c.notice(latest)
		case <-time.After(grace):
		case <-ctx.Done():
		}
		return c.notice(known.Latest)
	}
}

// Check asks for the latest release now and describes the result.
func (c Checker) Check(ctx context.Context) (string, error) {
	latest, err := c.latest(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot check for a new version: %w", err)
	}
	if c.Cache != "" {
		_ = c.write(cache{time.Now(), latest}) // Only saves a later request.
	}
	if text := c.notice(latest); text != "" {
		return text, nil
	}
	if _, ok := parse(c.Version); !ok {
		return fmt.Sprintf("The latest release is %s. This is a development build (%s), so they cannot be compared.", latest, c.Version), nil
	}
	return fmt.Sprintf("rowpull %s is up to date.", c.Version), nil
}

func (c Checker) notice(latest string) string {
	if !newer(latest, c.Version) {
		return ""
	}
	how := LatestURL
	if c.Go {
		how = goInstall
	}
	return fmt.Sprintf("rowpull %s is available, you have %s. Update: %s", latest, c.Version, how)
}

// latest reads the version from the redirect, so it needs no API and no token.
func (c Checker) latest(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "rowpull")
	client := http.Client{CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if strings.Contains(next.URL.Path, tagPath) {
			return http.ErrUseLastResponse
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	_, tag, _ := strings.Cut(resp.Header.Get("Location"), tagPath)
	if _, ok := parse(tag); !ok {
		return "", fmt.Errorf("no release found, the server answered %s", resp.Status)
	}
	return tag, nil
}

func (c Checker) read() (known cache) {
	data, err := os.ReadFile(c.Cache)
	if err != nil || json.Unmarshal(data, &known) != nil {
		return cache{}
	}
	return known
}

func (c Checker) write(known cache) error {
	data, err := json.Marshal(known)
	if err != nil {
		return err
	}
	dir := filepath.Dir(c.Cache)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".update-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), c.Cache)
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}

var release = regexp.MustCompile(`^v(\d{1,9})\.(\d{1,9})\.(\d{1,9})$`)

// parse accepts plain releases only. This also keeps anything else that a server
// or the cache may contain off the screen.
func parse(version string) (parts [3]int, ok bool) {
	m := release.FindStringSubmatch(version)
	if m == nil {
		return parts, false
	}
	for i := range parts {
		parts[i], _ = strconv.Atoi(m[i+1]) // Nine digits always fit.
	}
	return parts, true
}

func newer(latest, current string) bool {
	l, okL := parse(latest)
	c, okC := parse(current)
	if !okL || !okC {
		return false
	}
	for i := range l {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

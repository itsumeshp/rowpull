package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, tt := range []struct {
		latest, current string
		want            bool
	}{
		{"v0.3.3", "v0.3.2", true}, {"v0.10.0", "v0.9.9", true}, {"v1.0.0", "v0.99.99", true},
		{"v0.3.2", "v0.3.2", false}, {"v0.3.1", "v0.3.2", false}, {"v0.9.9", "v0.10.0", false},
		{"v0.4.0", "dev", false}, {"v0.4.0", "v0.3.3-0.20261228114514-abcdefabcdef", false},
		{"", "v0.3.2", false}, {"v9.9.9\x1b[31m", "v0.3.2", false}, {"v9.9.9\n", "v0.3.2", false},
	} {
		if got := newer(tt.latest, tt.current); got != tt.want {
			t.Errorf("newer(%q, %q) = %v", tt.latest, tt.current, got)
		}
	}
}

// server answers like GitHub and counts the requests.
func server(t *testing.T, location string) (string, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old":
			http.Redirect(w, r, "/latest", http.StatusMovedPermanently)
		case "/latest":
			hits.Add(1)
			if location == "" {
				http.NotFound(w, r)
				return
			}
			http.Redirect(w, r, location, http.StatusFound)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL, &hits
}

func checker(t *testing.T, url string) Checker {
	t.Helper()
	return Checker{Version: "v0.3.2", URL: url, Cache: filepath.Join(t.TempDir(), "new", "update.json")}
}

func TestStartAsksOnceADay(t *testing.T) {
	url, hits := server(t, "/x/releases/tag/v0.4.0")
	c := checker(t, url+"/latest")
	for range 3 {
		got := c.Start(context.Background())()
		if !strings.Contains(got, "v0.4.0 is available, you have v0.3.2") || !strings.Contains(got, LatestURL) {
			t.Fatalf("got %q", got)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("%d requests, want 1", hits.Load())
	}
	for _, checked := range []time.Time{time.Now().Add(-25 * time.Hour), time.Now().Add(time.Hour)} {
		if err := c.write(cache{checked, "v0.3.2"}); err != nil {
			t.Fatal(err)
		}
		before := hits.Load()
		if got := c.Start(context.Background())(); !strings.Contains(got, "v0.4.0") || hits.Load() != before+1 {
			t.Errorf("checked %v: got %q", checked, got)
		}
	}
	c.Version = "v0.4.0" // After the update the cached answer is no news.
	if got := c.Start(context.Background())(); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestStartIsSilent(t *testing.T) {
	url, hits := server(t, "")
	c := checker(t, url+"/latest")
	for range 2 {
		if got := c.Start(context.Background())(); got != "" {
			t.Errorf("got %q", got)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("a failure was repeated: %d requests", hits.Load())
	}

	dev := checker(t, url+"/latest")
	dev.Version = "dev"
	blocked := checker(t, url+"/latest")
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	blocked.Cache = filepath.Join(file, "update.json")
	nowhere := checker(t, url+"/latest")
	nowhere.Cache = ""
	for _, c := range []Checker{dev, blocked, nowhere} {
		if got := c.Start(context.Background())(); got != "" {
			t.Errorf("got %q", got)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("%d requests, want no more", hits.Load())
	}
}

func TestStartDoesNotHang(t *testing.T) {
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer s.Close()
	defer close(release)
	begin := time.Now()
	if got := checker(t, s.URL).Start(context.Background())(); got != "" {
		t.Errorf("got %q", got)
	}
	if took := time.Since(begin); took > 3*time.Second {
		t.Errorf("waited %v", took)
	}
}

func TestCheck(t *testing.T) {
	url, _ := server(t, "/x/releases/tag/v0.4.0")
	for _, tt := range []struct {
		version string
		goBuild bool
		want    string
	}{
		{"v0.3.2", false, LatestURL}, {"v0.3.2", true, goInstall},
		{"v0.4.0", false, "up to date"}, {"dev", false, "development build"},
	} {
		c := checker(t, url+"/old") // A renamed repository redirects first.
		c.Version, c.Go = tt.version, tt.goBuild
		if got, err := c.Check(context.Background()); err != nil || !strings.Contains(got, tt.want) {
			t.Errorf("%s: %q, %v", tt.version, got, err)
		}
	}
	for _, location := range []string{"", "/x/releases", "/x/releases/tag/nightly"} {
		url, _ := server(t, location)
		if got, err := checker(t, url+"/latest").Check(context.Background()); err == nil {
			t.Errorf("location %q: got %q", location, got)
		}
	}
}

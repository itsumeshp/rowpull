package main

import (
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"testing"
)

func TestVersionName(t *testing.T) {
	info := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	for _, tt := range []struct {
		linked string
		info   *debug.BuildInfo
		want   string
	}{
		{"v0.1.0", info("v0.0.9"), "v0.1.0"}, {"", info("v0.1.0"), "v0.1.0"},
		{"", info("(devel)"), "dev"}, {"", info(""), "dev"}, {"", nil, "dev"},
	} {
		if got := versionName(tt.linked, tt.info); got != tt.want {
			t.Errorf("versionName(%q, %+v) = %q, want %q", tt.linked, tt.info, got, tt.want)
		}
	}
}

// The release build depends on the name of the variable.
func TestReleaseBuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rowpull")
	if out, err := exec.Command("go", "build", "-ldflags", "-X main.version=v9.8.7", "-o", path, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err := exec.Command(path, "--version").Output()
	if err != nil || string(out) != "rowpull v9.8.7\n" {
		t.Errorf("got %q, %v", out, err)
	}
}

func TestWantsNotice(t *testing.T) {
	for _, tt := range []struct {
		variable string
		terminal bool
		want     bool
	}{{"", true, true}, {"", false, false}, {"CI", true, false}, {"ROWPULL_NO_UPDATE_CHECK", true, false}} {
		getenv := func(name string) string {
			if name == tt.variable {
				return "1"
			}
			return ""
		}
		if got := wantsNotice(getenv, tt.terminal); got != tt.want {
			t.Errorf("wantsNotice(%q, %v) = %v", tt.variable, tt.terminal, got)
		}
	}
}

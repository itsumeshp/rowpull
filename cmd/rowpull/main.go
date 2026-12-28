// Command rowpull copies one row and everything it needs from a MySQL database.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"syscall"

	"github.com/itsumeshp/rowpull/internal/cli"
	"github.com/itsumeshp/rowpull/internal/ui"
	"github.com/itsumeshp/rowpull/internal/update"
)

// version is set by the release build with -ldflags "-X main.version=v0.1.0".
var version string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := start(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

// start runs the command, and then says if there is a newer version.
func start(ctx context.Context, args []string) int {
	info, _ := debug.ReadBuildInfo()
	name := versionName(version, info)
	checker := update.Checker{Version: name, Go: version == "", URL: update.LatestURL, Cache: update.CacheFile()}
	if len(args) > 0 && args[0] == "update" && !slices.ContainsFunc(args, isHelp) {
		return runUpdate(ctx, args[1:], checker)
	}
	notice := func() string { return "" }
	if wantsNotice(os.Getenv, ui.IsTerminal(os.Stdin) && ui.IsTerminal(os.Stderr)) {
		notice = checker.Start(ctx)
	}
	code := cli.ExitOK
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-version") {
		if _, err := fmt.Println("rowpull " + name); err != nil {
			code = cli.ExitFailure
		}
	} else {
		code = run(ctx)
	}
	if ctx.Err() == nil {
		if text := notice(); text != "" {
			_, _ = fmt.Fprintln(os.Stderr, "\n"+text)
		}
	}
	return code
}

func isHelp(arg string) bool { return arg == "--help" || arg == "-help" || arg == "-h" || arg == "--h" }

// wantsNotice keeps scripts and CI free of the notice and of its request.
func wantsNotice(getenv func(string) string, terminal bool) bool {
	return terminal && getenv("CI") == "" && getenv(update.OffVariable) == ""
}

func runUpdate(ctx context.Context, args []string, checker update.Checker) int {
	if len(args) != 1 || args[0] != "--check" {
		_, _ = fmt.Fprintln(os.Stderr, "rowpull: error: use 'rowpull update --check'. It only looks for a new version, and installs nothing")
		return cli.ExitUsage
	}
	text, err := checker.Check(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "rowpull: error:", err)
		return cli.ExitFailure
	}
	if _, err := fmt.Println(text); err != nil {
		return cli.ExitFailure
	}
	return cli.ExitOK
}

func run(ctx context.Context) int {
	dir, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "rowpull: error: cannot find the current directory:", err)
		return cli.ExitFailure
	}
	return cli.RunEnv(ctx, os.Args[1:], cli.Env{
		Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv, Dir: dir,
		UI:             ui.Terminal(os.Stdin, os.Stderr, os.Getenv), // Stdout may go to a file or a pipe.
		StdoutTerminal: ui.IsTerminal(os.Stdout),
	})
}

// versionName prefers the version of the release build, then the module version
// that 'go install ...@v0.1.0' records.
func versionName(linked string, info *debug.BuildInfo) string {
	switch {
	case linked != "":
		return linked
	case info != nil && info.Main.Version != "" && info.Main.Version != "(devel)":
		return info.Main.Version
	}
	return "dev"
}

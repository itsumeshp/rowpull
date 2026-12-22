// Command rowpull copies one row and everything it needs from a MySQL database.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/itsumeshp/rowpull/internal/cli"
)

// version is set by the release build with -ldflags "-X main.version=v0.1.0".
var version string

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "-version") {
		info, _ := debug.ReadBuildInfo()
		if _, err := fmt.Println("rowpull " + versionName(version, info)); err != nil {
			os.Exit(cli.ExitFailure)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx)
	stop()
	os.Exit(code)
}

func run(ctx context.Context) int {
	dir, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "rowpull: error: cannot find the current directory:", err)
		return cli.ExitFailure
	}
	return cli.RunEnv(ctx, os.Args[1:], cli.Env{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv, Dir: dir,
		Interactive:    isTerminal(os.Stdin) && isTerminal(os.Stderr),
		StdoutTerminal: isTerminal(os.Stdout),
	})
}

// isTerminal treats every character device except the null device as a terminal.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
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

package ui

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"golang.org/x/term"
)

// IsTerminal reports whether a file is a terminal.
func IsTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// Terminal returns the UI for a real terminal, or nil if one of the files is none.
func Terminal(in, out *os.File, getenv func(string) string) *UI {
	if !IsTerminal(in) || !IsTerminal(out) {
		return nil
	}
	dumb := getenv("TERM") == "dumb" || runtime.GOOS != "windows" && getenv("TERM") == ""
	if !dumb && !enableSequences(out) {
		dumb = true
	}
	return New(Config{
		In: in, Out: out, Dumb: dumb, Colour: getenv("NO_COLOR") == "", Unicode: isUTF8(getenv),
		Size: func() (int, int) {
			columns, rows, err := term.GetSize(int(out.Fd()))
			if err != nil {
				return 0, 0
			}
			return columns, rows
		},
		Raw: func() (func(), error) {
			state, err := term.MakeRaw(int(in.Fd()))
			if err != nil {
				return nil, err
			}
			return func() { _ = term.Restore(int(in.Fd()), state) }, nil
		},
	})
}

// isUTF8 reads the locale. A name without a charset, such as en_IN, has a default
// that only the system knows.
func isUTF8(getenv func(string) string) bool {
	if runtime.GOOS == "windows" {
		return true // Go writes to the console in UTF-16.
	}
	locale := ""
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if locale = getenv(name); locale != "" {
			break
		}
	}
	_, charset, named := strings.Cut(locale, ".")
	switch {
	case locale == "" || locale == "C" || locale == "POSIX":
		return false
	case !named:
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "locale", "charmap").Output()
		if err != nil {
			return false
		}
		charset = strings.TrimSpace(string(out))
	}
	charset, _, _ = strings.Cut(charset, "@")
	return strings.EqualFold(strings.ReplaceAll(charset, "-", ""), "utf8")
}

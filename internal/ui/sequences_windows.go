package ui

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableSequences makes the console understand escape sequences. Consoles before
// Windows 10 cannot.
func enableSequences(f *os.File) bool {
	var mode uint32
	h := windows.Handle(f.Fd())
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}

//go:build !windows

package ui

import "os"

func enableSequences(*os.File) bool { return true }

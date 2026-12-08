//go:build windows

package ceremonytui

import (
	"os"

	"golang.org/x/sys/windows"
)

func isTerminal(f *os.File) bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}

// enableANSI turns on escape sequences in the Windows console (Windows 10
// and later); without them the plain log is used.
func enableANSI(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}

func termWidth(w any) int {
	if f, ok := w.(*os.File); ok {
		var info windows.ConsoleScreenBufferInfo
		if windows.GetConsoleScreenBufferInfo(windows.Handle(f.Fd()), &info) == nil {
			if n := int(info.Window.Right - info.Window.Left + 1); n > 0 {
				return n
			}
		}
	}
	return 80
}

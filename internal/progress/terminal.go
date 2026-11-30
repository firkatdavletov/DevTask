package progress

import (
	"syscall"
	"unsafe"
)

// TIOCGWINSZ both checks for a terminal and retrieves its width on macOS/Linux.
func terminalWidth(fd uintptr) (int, bool) {
	var size struct{ rows, columns, x, y uint16 }
	_, _, err := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	return int(size.columns), err == 0
}

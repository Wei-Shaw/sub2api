//go:build linux || darwin || freebsd || netbsd || openbsd

package graceful

import (
	"fmt"
	"net"
	"os"
	"syscall"
)

const (
	inheritedListenerFD = 3
	inheritedCtrlReadFD = 4
	inheritedEvtWriteFD = 5
)

// ensureStandardFDs guarantees file descriptors 0, 1, and 2 are open (pointing to
// /dev/null if closed by a parent daemonizer) before the supervisor allocates any
// sockets or pipes. This prevents net.Listen / os.Pipe from taking FD 0/1/2 and
// ensures cmd.ExtraFiles always maps deterministically to FDs 3, 4, and 5.
func ensureStandardFDs() error {
	var extraFDs []int
	defer func() {
		for _, fd := range extraFDs {
			_ = syscall.Close(fd)
		}
	}()

	for fd := 0; fd <= 2; fd++ {
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err == nil {
			continue
		}
		for {
			// Use raw syscall.Open (not os.OpenFile) so Go's *os.File GC finalizer
			// never closes the restored stdio descriptor during garbage collection.
			opened, err := syscall.Open(os.DevNull, syscall.O_RDWR, 0)
			if err != nil {
				return fmt.Errorf("open %s for closed stdio fd %d: %w", os.DevNull, fd, err)
			}
			if opened == fd {
				break
			}
			if opened > 2 {
				extraFDs = append(extraFDs, opened)
				return fmt.Errorf("unexpectedly allocated fd %d while restoring stdio fd %d", opened, fd)
			}
			// opened filled an earlier missing slot <= 2; loop if current fd still needs filling.
			if err := syscall.Fstat(fd, &st); err == nil {
				break
			}
		}
	}
	return nil
}

// dupListenerFile duplicates a listening socket FD without clearing O_NONBLOCK
// on the shared kernel open file description.
//
// Calling (*net.TCPListener).File() directly marks the returned *os.File as
// kindSock, causing exec.Cmd.Start() -> (*os.File).Fd() to clear O_NONBLOCK and
// stall an active worker's concurrent Accept() loop. Duplicating the raw FD via
// SyscallConn + os.NewFile (kindNewFile) preserves O_NONBLOCK across processes.
func dupListenerFile(ln net.Listener) (*os.File, error) {
	sc, ok := ln.(syscall.Conn)
	if !ok {
		return nil, fmt.Errorf("listener %T does not implement syscall.Conn", ln)
	}
	rawConn, err := sc.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("listener syscall conn: %w", err)
	}

	var (
		dupFD  int
		dupErr error
	)
	if err := rawConn.Control(func(fd uintptr) {
		syscall.ForkLock.RLock()
		defer syscall.ForkLock.RUnlock()
		dupFD, dupErr = syscall.Dup(int(fd))
		if dupErr == nil {
			syscall.CloseOnExec(dupFD)
		}
	}); err != nil {
		return nil, fmt.Errorf("listener raw control: %w", err)
	}
	if dupErr != nil {
		return nil, fmt.Errorf("dup listener fd: %w", dupErr)
	}

	f := os.NewFile(uintptr(dupFD), "sub2api-listener")
	if f == nil {
		_ = syscall.Close(dupFD)
		return nil, fmt.Errorf("wrap listener fd %d failed", dupFD)
	}
	return f, nil
}

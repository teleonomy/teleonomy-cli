//go:build darwin || linux

package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func runSSHWithEcho(cmd *exec.Cmd, input, output *os.File) (bool, error) {
	size, err := pty.GetsizeFull(input)
	if err != nil || size.Cols == 0 {
		return false, nil
	}
	master, slave, err := pty.Open()
	if err != nil {
		return false, nil
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	if err := pty.Setsize(master, size); err != nil {
		return false, nil
	}
	masterFD := int(master.Fd())
	if err := unix.SetNonblock(masterFD, true); err != nil {
		return false, nil
	}
	// OpenSSH still has a controlling terminal for authentication, input,
	// and window size. Put its bulk session output on a pipe so it does not
	// have to travel through the kernel's terminal line discipline twice.
	fromSSH, sshOutput, err := os.Pipe()
	if err != nil {
		return false, nil
	}
	defer func() { _ = fromSSH.Close() }()
	defer func() { _ = sshOutput.Close() }()
	outputFD := int(fromSSH.Fd())
	if err := unix.SetNonblock(outputFD, true); err != nil {
		return false, nil
	}

	stdin := int(input.Fd())
	// macOS cannot poll /dev/tty, which the installer gives as stdin.
	probe := []unix.PollFd{{Fd: int32(stdin), Events: unix.POLLIN}} //nolint:gosec // G115: Unix file descriptors fit int32.
	if _, err := unix.Poll(probe, 0); (err != nil && !errors.Is(err, unix.EINTR)) || probe[0].Revents&unix.POLLNVAL != 0 {
		return false, nil
	}
	original, err := term.MakeRaw(stdin)
	if err != nil {
		return false, nil
	}
	defer func() { _ = term.Restore(stdin, original) }()

	// OpenSSH sends the modes of its terminal to the machine.
	if err := term.Restore(int(slave.Fd()), original); err != nil {
		return false, nil
	}

	signals, stopSignals, err := sshSignalPipe()
	if err != nil {
		return false, nil
	}
	defer stopSignals()

	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, sshOutput, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		return true, err
	}
	_ = slave.Close()
	_ = sshOutput.Close()

	echo := sshEcho{out: output, width: min(int(size.Cols), maxEchoColumns), height: int(size.Rows)}
	ended, err := pumpSSH(masterFD, outputFD, input, &echo, signals, cmd.Process)
	_ = echo.erase()
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return true, err
	}
	err = cmd.Wait()
	if ended != 0 {
		// OpenSSH exits as if the connection was lost. Do not connect again.
		return true, exitCode(128 + int(ended))
	}
	return true, err
}

// sshSignalPipe wakes the blocked relay on resize or termination without
// checking the terminal or SSH process periodically.
func sshSignalPipe() (*os.File, func(), error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGWINCH, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case sig := <-signals:
				if _, err := writer.Write([]byte{byte(sig.(syscall.Signal))}); err != nil { //nolint:gosec // G115: the registered signals fit in a byte.
					return
				}
			case <-done:
				return
			}
		}
	}()
	return reader, func() {
		signal.Stop(signals)
		close(done)
		_ = writer.Close()
		<-stopped
		_ = reader.Close()
	}, nil
}

// pumpSSH relays until ssh closes its output. ended is the signal that asked
// this process to stop, if any.
func pumpSSH(masterFD, outputFD int, input *os.File, echo *sshEcho, signals *os.File, child *os.Process) (ended syscall.Signal, err error) {
	fds := []unix.PollFd{
		{Fd: int32(masterFD), Events: unix.POLLIN},     //nolint:gosec // G115: Unix file descriptors fit int32.
		{Fd: int32(input.Fd()), Events: unix.POLLIN},   //nolint:gosec // G115: Unix file descriptors fit int32.
		{Fd: int32(signals.Fd()), Events: unix.POLLIN}, //nolint:gosec // G115: Unix file descriptors fit int32.
		{Fd: int32(outputFD), Events: unix.POLLIN},     //nolint:gosec // G115: Unix file descriptors fit int32.
	}
	received, typed := make([]byte, 64<<10), make([]byte, 4096)
	var toSSH []byte
	var pendingSignals [32]byte
	for {
		if _, err := unix.Poll(fds, -1); errors.Is(err, unix.EINTR) {
			continue
		} else if err != nil {
			return ended, err
		}
		if fds[2].Revents != 0 {
			n, err := signals.Read(pendingSignals[:])
			if err != nil {
				return ended, err
			}
			for _, raw := range pendingSignals[:n] {
				sig := syscall.Signal(raw)
				if sig != syscall.SIGWINCH {
					ended = sig
					_ = child.Signal(sig)
				} else if size, err := pty.GetsizeFull(input); err == nil {
					echo.resize(int(size.Cols), int(size.Rows))
					_ = unix.IoctlSetWinsize(masterFD, unix.TIOCSWINSZ, &unix.Winsize{
						Row: size.Rows, Col: size.Cols, Xpixel: size.X, Ypixel: size.Y,
					})
				}
			}
		}
		for _, i := range [...]int{0, 3} {
			if fds[i].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) == 0 {
				continue
			}
			n, err := readSSHBatch(int(fds[i].Fd), received)
			if n > 0 {
				if writeErr := echo.remote(received[:n]); writeErr != nil {
					return ended, writeErr
				}
			}
			if errors.Is(err, io.EOF) || errors.Is(err, unix.EIO) {
				if i == 3 {
					return ended, nil
				}
				// The controlling terminal can hang up before buffered SSH
				// output has been drained from the pipe.
				fds[0].Fd, fds[1].Fd = -1, -1
				toSSH = nil
				continue
			}
			if err != nil {
				return ended, err
			}
		}
		if len(toSSH) == 0 && fds[1].Fd >= 0 && fds[1].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 {
			n, err := input.Read(typed)
			if err != nil {
				return ended, err
			}
			toSSH = typed[:n]
			if err := echo.input(toSSH); err != nil {
				return ended, err
			}
		}
		if len(toSSH) > 0 {
			n, err := unix.Write(masterFD, toSSH)
			if errors.Is(err, unix.EIO) {
				fds[0].Fd, fds[1].Fd = -1, -1
				toSSH = nil
				continue
			}
			if err != nil && !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EINTR) {
				return ended, err
			}
			if n > 0 {
				toSSH = toSSH[n:]
			}
		}
		if len(toSSH) > 0 {
			fds[0].Events = unix.POLLIN | unix.POLLOUT
			fds[1].Events = 0
		} else {
			fds[0].Events = unix.POLLIN
			fds[1].Events = unix.POLLIN
		}
	}
}

// Read every byte already queued by this descriptor. Batching avoids a
// terminal write and a fresh poll for each small chunk of bulk output.
func readSSHBatch(fd int, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := unix.Read(fd, buf[total:])
		if n > 0 {
			total += n
		}
		switch {
		case errors.Is(err, unix.EAGAIN):
			return total, nil
		case errors.Is(err, unix.EINTR):
			continue
		case err != nil:
			return total, err
		case n == 0:
			return total, io.EOF
		}
	}
	return total, nil
}

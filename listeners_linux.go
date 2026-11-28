//go:build linux

package caddysystemdproxy

import (
	"errors"
	"syscall"
)

func inspectSocket(fd int) (string, error) {
	kind, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil {
		return "", err
	}
	// Mark descriptors close-on-exec now that the proxy owns them.
	syscall.CloseOnExec(fd)
	switch kind {
	case syscall.SOCK_STREAM:
		listening, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN)
		if err != nil {
			return "", err
		}
		if listening == 0 {
			return "", errors.New("stream socket is not listening; use Accept=no")
		}
		return socketStream, nil
	case syscall.SOCK_DGRAM:
		return socketDatagram, nil
	default:
		return "", errors.New("unsupported socket type")
	}
}

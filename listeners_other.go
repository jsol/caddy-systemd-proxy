//go:build !linux

package caddysystemdproxy

import "errors"

func inspectSocket(int) (string, error) {
	return "", errors.New("systemd socket activation is supported only on Linux")
}

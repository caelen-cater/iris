//go:build !windows

package download

import (
	"errors"
	"syscall"
)

func inUse(err error) bool {
	return errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.ETXTBSY)
}

func otherDrive(err error) bool { return errors.Is(err, syscall.EXDEV) }

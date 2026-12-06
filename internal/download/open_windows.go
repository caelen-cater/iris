package download

import (
	"errors"
	"syscall"
)

// Sharing and lock violations
func inUse(err error) bool {
	return errors.Is(err, syscall.Errno(32)) || errors.Is(err, syscall.Errno(33))
}

func otherDrive(err error) bool { return errors.Is(err, syscall.Errno(17)) }

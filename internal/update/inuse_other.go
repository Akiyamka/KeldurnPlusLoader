//go:build !windows

package update

import (
	"errors"
	"syscall"
)

func inUse(err error) bool { return errors.Is(err, syscall.ETXTBSY) || errors.Is(err, syscall.EBUSY) }

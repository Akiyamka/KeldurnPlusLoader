package update

import (
	"errors"
	"syscall"
)

// inUse reports whether err means another process holds the file open (e.g. the game is running).
func inUse(err error) bool {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno == 5 /* ERROR_ACCESS_DENIED */ || errno == 32 /* ERROR_SHARING_VIOLATION */ || errno == 33 /* ERROR_LOCK_VIOLATION */
	}
	return false
}

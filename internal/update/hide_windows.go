package update

import "syscall"

// hideDir marks the loader's state folder hidden in Explorer (a leading dot hides nothing on Windows).
func hideDir(dir string) {
	if p, err := syscall.UTF16PtrFromString(dir); err == nil {
		syscall.SetFileAttributes(p, syscall.FILE_ATTRIBUTE_HIDDEN|syscall.FILE_ATTRIBUTE_DIRECTORY)
	}
}

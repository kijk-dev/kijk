package agents

import (
	"errors"
	"io/fs"

	"golang.org/x/sys/windows"
)

// lockCheck returns held, which reports whether a process holds the lock of a file. A missing file
// is not held.
func lockCheck() (held func(path string) (bool, error), err error) {
	return fileHeld, nil
}

// Windows cannot ask who holds a lock, so fileHeld takes a shared one and gives it back at once.
func fileHeld(path string) (bool, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case errors.Is(err, windows.ERROR_SHARING_VIOLATION):
		return true, nil
	case err != nil:
		return false, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(h)
	const all = ^uint32(0)
	var at windows.Overlapped
	err = windows.LockFileEx(h, windows.LOCKFILE_FAIL_IMMEDIATELY, 0, all, all, &at)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return true, nil
	}
	if err == nil {
		err = windows.UnlockFileEx(h, 0, all, all, &at)
	}
	if err != nil {
		return false, &fs.PathError{Op: "lock", Path: path, Err: err}
	}
	return false, nil
}

package agents

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// lockCheck returns held, which reports whether a process holds the flock of a file. A missing file
// is not held.
func lockCheck() (held func(path string) (bool, error), err error) {
	return flockHeld, nil
}

// flockHeld only asks: taking the lock, even for a moment, could stop the tool from taking it.
func flockHeld(path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	lk := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lk); err != nil {
		return false, &fs.PathError{Op: "fcntl", Path: path, Err: err}
	}
	return lk.Type != unix.F_UNLCK, nil
}

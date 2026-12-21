package agents

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// lockCheck returns held, which reports whether a process holds the flock of a file. A missing file
// is not held.
func lockCheck() (held func(path string) (bool, error), err error) {
	b, err := os.ReadFile("/proc/locks")
	if err != nil {
		return nil, err
	}
	// The device is left out: btrfs and overlayfs show another one there than for the file.
	inodes := map[string]bool{}
	for line := range strings.Lines(string(b)) {
		// "1: FLOCK  ADVISORY  WRITE 4242 08:01:131 0 EOF". A process that waits has "->" before FLOCK.
		if f := strings.Fields(line); len(f) > 5 && f[1] == "FLOCK" {
			inodes[f[5][strings.LastIndexByte(f[5], ':')+1:]] = true
		}
	}
	return func(path string) (bool, error) {
		var st unix.Stat_t
		err := unix.Stat(path, &st)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, &fs.PathError{Op: "stat", Path: path, Err: err}
		}
		return inodes[strconv.FormatUint(st.Ino, 10)], nil
	}, nil
}

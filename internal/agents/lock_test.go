package agents

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/kijk-dev/kijk/internal/agentstest"
)

func checkLock(path string) (bool, error) {
	held, err := lockCheck()
	if err != nil {
		return false, err
	}
	return held(path)
}

func isHeld(t *testing.T, path string) bool {
	t.Helper()
	held, err := checkLock(path)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func TestLockCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.lock")
	if isHeld(t, path) {
		t.Fatal("a missing file is held")
	}
	unlock, err := agentstest.TakeLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if !isHeld(t, path) {
		t.Error("a locked file is not held")
	}
	unlock()
	if isHeld(t, path) {
		t.Error("a file left behind by a closed agent is held")
	}
}

// A tool that cannot take its lock says that the conversation is open somewhere else.
func TestLockCheckNeverStopsTheTool(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.lock")
	write(t, path, "")
	if runtime.GOOS == "windows" {
		isHeld(t, path) // it has to take the lock for a moment there, so only what stays counts
	} else {
		started, stop, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(stopped)
			for i := 0; ; i++ {
				if _, err := checkLock(path); err != nil {
					t.Error(err)
				}
				if i == 0 {
					close(started)
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		}()
		<-started
		defer func() { close(stop); <-stopped }()
	}
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); {
		unlock, err := agentstest.TakeLock(path)
		if err != nil {
			t.Fatalf("the tool cannot take its lock: %v", err)
		}
		unlock()
	}
}

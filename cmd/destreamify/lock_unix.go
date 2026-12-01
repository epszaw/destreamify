//go:build unix

package main

import (
	"fmt"
	"os"
	"syscall"
)

// lockState takes an exclusive lock next to the state file so two runs do not
// overwrite each other's progress. The OS releases it when the process exits.
func lockState(state string) (func(), error) {
	f, err := os.OpenFile(state+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another destreamify run is using %s; wait for it or pass a different --state", state)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

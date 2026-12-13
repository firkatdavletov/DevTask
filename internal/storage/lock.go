package storage

import (
	"context"
	"os"
	"syscall"
	"time"
)

// LockFile takes a Python-compatible exclusive flock until the caller closes
// the file. With wait=false, contention returns syscall.EWOULDBLOCK immediately.
func LockFile(ctx context.Context, path string, wait bool) (*os.File, error) {
	lock, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0666)
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if err == syscall.EINTR {
			continue
		}
		if !wait || err != syscall.EWOULDBLOCK {
			lock.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	lock.Close()
	return nil, ctx.Err()
}

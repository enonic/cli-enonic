package common

import (
	"os"
	"path/filepath"
	"time"
)

// tokenLockStale is how old the lock of a token file is when the command that took it is taken to be gone. A
// command holds the lock only to read, compare and write the file, which takes milliseconds
var tokenLockStale = 10 * time.Second

const tokenLockRetry = 10 * time.Millisecond

// withTokenLock runs update while no other CLI command reads and writes the token file at the path. A login,
// a refresh and a logout each decide what to write from what the file holds: without the lock, a refresh that
// found the login it refreshed could write it back over a login made meanwhile, whose key cleanup had already
// removed the key of the refreshed one.
//
// The lock is a file beside the token file, made as only one command can make it. A command that cannot make
// it for another reason, e.g. in a directory it may not write to, goes on without: its update fails on its own
func withTokenLock(path string, update func() error) error {
	dir := filepath.Dir(path)
	os.MkdirAll(dir, 0700)
	lock := filepath.Join(dir, "."+filepath.Base(path)+".lock")
	for {
		file, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			file.Close()
			defer os.Remove(lock)
			break
		}
		if !os.IsExist(err) {
			break
		}
		if info, err := os.Stat(lock); err == nil && time.Since(info.ModTime()) > tokenLockStale {
			os.Remove(lock)
			continue
		}
		time.Sleep(tokenLockRetry)
	}
	return update()
}

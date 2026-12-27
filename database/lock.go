package database

import "sync"

var writeMu sync.Mutex

// WithWriteLock serializes multi-statement SQLite write transactions across
// inbound, egress, traffic policy, and simple routing services to eliminate
// check-then-act (TOCTOU) reference races and SQLite single-writer contention.
func WithWriteLock(fn func() error) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	return fn()
}

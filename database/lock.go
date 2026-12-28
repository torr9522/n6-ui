package database

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	writeMu              sync.Mutex
	sqliteRawBusyCount   int64
	sqliteInternalRetry  int64
)

type SQLiteContentionStats struct {
	RawBusyCount       int64 `json:"rawBusyCount"`
	InternalRetryCount int64 `json:"internalRetryCount"`
}

func GetSQLiteContentionStats() SQLiteContentionStats {
	return SQLiteContentionStats{
		RawBusyCount:       atomic.LoadInt64(&sqliteRawBusyCount),
		InternalRetryCount: atomic.LoadInt64(&sqliteInternalRetry),
	}
}

func ResetSQLiteContentionStats() {
	atomic.StoreInt64(&sqliteRawBusyCount, 0)
	atomic.StoreInt64(&sqliteInternalRetry, 0)
}

func IsSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "sqlite_locked")
}

// WithWriteLock serializes SQLite write transactions across all foreground and
// background writers (traffic stats, config history, access IP, inbounds, egress,
// traffic policies, and simple live-sync) and performs bounded whole-transaction
// retries on transient SQLITE_BUSY/SQLITE_LOCKED while preserving journal_mode=delete
// single-file backup compatibility.
func WithWriteLock(fn func() error) error {
	writeMu.Lock()
	defer writeMu.Unlock()

	const maxAttempts = 8
	backoff := 15 * time.Millisecond
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		if !IsSQLiteBusyError(err) {
			return err
		}
		atomic.AddInt64(&sqliteRawBusyCount, 1)
		lastErr = err
		if attempt+1 < maxAttempts {
			atomic.AddInt64(&sqliteInternalRetry, 1)
			time.Sleep(backoff)
			if backoff < 200*time.Millisecond {
				backoff *= 2
				if backoff > 200*time.Millisecond {
					backoff = 200 * time.Millisecond
				}
			}
		}
	}
	return lastErr
}

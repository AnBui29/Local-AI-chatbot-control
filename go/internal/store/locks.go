package store

import (
	"os"
	"path/filepath"
	"time"
)

// AcquireInstanceLock inserts a lock or steals an orphaned one.
func (db *DB) AcquireInstanceLock(instanceID string, ownerPID int) (bool, error) {
	now := Now()
	existing, err := db.QueryOne("SELECT * FROM instance_locks WHERE instance_id = ?", instanceID)
	if err != nil {
		return false, err
	}
	if existing == nil {
		_, err := db.Exec("INSERT INTO instance_locks (instance_id, owner_pid, acquired_at, heartbeat_at) VALUES (?, ?, ?, ?)",
			instanceID, ownerPID, now, now)
		if err != nil {
			// A concurrent insert means another writer owns it.
			return false, nil
		}
		return true, nil
	}
	if db.lockIsOrphan(existing) {
		// Conditional steal: only the caller that still sees the same owner and
		// heartbeat wins, so two restarts cannot both believe they own the lock.
		result, err := db.Exec("UPDATE instance_locks SET owner_pid = ?, acquired_at = ?, heartbeat_at = ? "+
			"WHERE instance_id = ? AND owner_pid = ? AND heartbeat_at = ?",
			ownerPID, now, now, instanceID, existing["owner_pid"], existing["heartbeat_at"])
		if err != nil {
			return false, err
		}
		affected, _ := result.RowsAffected()
		return affected == 1, nil
	}
	return false, nil
}

func (db *DB) HeartbeatInstanceLock(instanceID string, ownerPID int) error {
	_, err := db.Exec("UPDATE instance_locks SET heartbeat_at = ? WHERE instance_id = ? AND owner_pid = ?",
		Now(), instanceID, ownerPID)
	return err
}

func (db *DB) ReleaseInstanceLock(instanceID string) error {
	_, err := db.Exec("DELETE FROM instance_locks WHERE instance_id = ?", instanceID)
	return err
}

func (db *DB) lockIsOrphan(lock Row) bool {
	ownerPID := asInt(lock["owner_pid"])
	heartbeat, ok := ParseTime(asString(lock["heartbeat_at"]))
	if !ok {
		return true
	}
	if time.Since(heartbeat) > 60*time.Second {
		return true
	}
	return !pidAlive(ownerPID)
}

// ClearStaleLocks removes locks older than 60 seconds (restart recovery).
func (db *DB) ClearStaleLocks(botsDir string) error {
	rows, err := db.Query("SELECT * FROM instance_locks")
	if err != nil {
		return err
	}
	for _, row := range rows {
		heartbeat, ok := ParseTime(asString(row["heartbeat_at"]))
		if ok && time.Since(heartbeat) <= 60*time.Second {
			continue
		}
		instanceID := asString(row["instance_id"])
		if _, err := db.Exec("DELETE FROM instance_locks WHERE instance_id = ?", instanceID); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(botsDir, instanceID, "auth", ".lock"))
	}
	return nil
}

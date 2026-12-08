package store

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// backupVacuumInto is a variable so the fallback path can be tested without a
// second volume. Production always uses SQLite's online VACUUM INTO.
var backupVacuumInto = func(db *DB, dest string) error {
	quoted := "'" + strings.ReplaceAll(dest, "'", "''") + "'"
	_, err := db.Exec("VACUUM INTO " + quoted)
	return err
}

// BackupTo writes a consistent online snapshot of the database to dest.
//
// SQLite's VACUUM INTO is used instead of copying .db/.wal by hand: it reads a
// single snapshot while WAL is active and produces a standalone database. The
// destination must not exist so a failed backup cannot silently overwrite a
// previous good one.
//
// Some Windows volumes accept normal file writes but make SQLite fail to open
// VACUUM INTO's destination directly (observed with error 14 on a secondary
// fixed volume). In that case the snapshot is staged beside the live database
// and copied to dest, which still produces the same standalone database and
// keeps the destination-must-not-exist guarantee. The OS temp directory is not
// used because the same SQLite VFS can also refuse it.
func (db *DB) BackupTo(dest string) error {
	if strings.TrimSpace(dest) == "" {
		return fmt.Errorf("backup destination is empty")
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("backup destination already exists: %s", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := backupVacuumInto(db, dest); err == nil {
		return nil
	} else {
		// VACUUM INTO may have created an empty/partial file before failing.
		_ = os.Remove(dest)
		firstErr := err
		staged, stageErr := stageBackup(db)
		if stageErr != nil {
			return fmt.Errorf("vacuum into backup: %w (staged fallback: %v)", firstErr, stageErr)
		}
		defer os.Remove(staged)
		if copyErr := copyFile(staged, dest); copyErr != nil {
			_ = os.Remove(dest)
			return fmt.Errorf("vacuum into backup: %w (copy fallback: %v)", firstErr, copyErr)
		}
		return nil
	}
}

func stageBackup(db *DB) (string, error) {
	stageDir := filepath.Dir(db.Path)
	if stageDir == "" {
		stageDir = "."
	}
	file, err := os.CreateTemp(stageDir, ".cpbackup-*.db")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	// VACUUM INTO refuses to overwrite an existing destination.
	if err := os.Remove(path); err != nil {
		return "", err
	}
	if err := backupVacuumInto(db, path); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// IntegrityCheck opens a database read-only and runs SQLite's integrity check.
func IntegrityCheck(path string) (string, error) {
	dsn := "file:" + filepath.ToSlash(path) + "?mode=ro"
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	var result string
	if err := conn.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return "", err
	}
	return result, nil
}

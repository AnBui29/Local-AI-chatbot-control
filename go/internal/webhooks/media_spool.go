package webhooks

import (
	"os"
	"path/filepath"
	"time"
)

// CleanupMediaSpool removes spool files older than maxAge. A spool file is
// consumed by a media.ingest job shortly after the webhook commits; anything
// this old is an orphan from a crash or an abandoned job. Files are never
// removed while they are young enough to belong to an in-flight job.
func CleanupMediaSpool(botRoot string, maxAge time.Duration) (int, error) {
	dir := filepath.Join(botRoot, "data", "media_spool")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err == nil {
			removed++
		}
	}
	return removed, nil
}

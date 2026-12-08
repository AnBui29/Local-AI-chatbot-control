package worker

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// fileLogger appends lifecycle lines to data/bots/<instance_id>/logs/worker.log.
// The Bot Manager also redirects the worker's stdout/stderr into that file, so
// writes are kept line-sized and O_APPEND for safe interleaving.
type fileLogger struct {
	mu   sync.Mutex
	file *os.File
}

func openFileLogger(path string) (*fileLogger, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &fileLogger{file: file}, nil
}

// printf writes one timestamped line; a nil logger is a no-op so logging can
// never fail the worker.
func (l *fileLogger) printf(format string, args ...any) {
	if l == nil || l.file == nil {
		return
	}
	line := fmt.Sprintf(format, args...)
	stamp := time.Now().Format("2006-01-02T15:04:05")
	l.mu.Lock()
	_, _ = fmt.Fprintf(l.file, "[%s] %s\n", stamp, line)
	l.mu.Unlock()
}

func (l *fileLogger) close() {
	if l == nil || l.file == nil {
		return
	}
	l.mu.Lock()
	_ = l.file.Close()
	l.file = nil
	l.mu.Unlock()
}

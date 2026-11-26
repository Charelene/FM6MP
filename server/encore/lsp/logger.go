package lsp

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Logger writes timestamped lines to stdout and to a log file.
type Logger struct {
	mu   sync.Mutex
	out  []io.Writer
	file *os.File
}

// NewLogger opens dir/requests.log (append) and mirrors everything to w (usually os.Stdout). An empty dir logs to w only.
func NewLogger(w io.Writer, dir string) (*Logger, error) {
	l := &Logger{}
	if w != nil {
		l.out = append(l.out, w)
	}
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(filepath.Join(dir, "requests.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		l.file = f
		l.out = append(l.out, f)
	}
	return l, nil
}

// Close closes the file.
func (l *Logger) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	return l.file.Close()
}

// Block writes a multi-line entry atomically; the first line gets the timestamp.
func (l *Logger) Block(lines ...string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ts := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for i, s := range lines {
		var line string
		if i == 0 {
			line = fmt.Sprintf("[%s] %s\n", ts, s)
		} else {
			line = "    " + s + "\n"
		}
		for _, w := range l.out {
			io.WriteString(w, line)
		}
	}
}

// Printf logs one line.
func (l *Logger) Printf(format string, a ...any) { l.Block(fmt.Sprintf(format, a...)) }

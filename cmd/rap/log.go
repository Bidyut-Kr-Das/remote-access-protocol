package main

import (
	"os"
	"sync"
)

const maxLog = 4 << 20

// logFile keeps rap.log and one older part, rap.log.1.
type logFile struct {
	mu   sync.Mutex
	path string
	file *os.File
	size int64
}

func openLog(path string) (*logFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	l := &logFile{path: path, file: f}
	if st, err := f.Stat(); err == nil {
		l.size = st.Size()
	}
	return l, nil
}

func (l *logFile) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size > maxLog {
		// A viewer process may hold the file open, so empty it instead of renaming it.
		if old, err := os.ReadFile(l.path); err == nil && os.WriteFile(l.path+".1", old, 0o600) == nil {
			os.Truncate(l.path, 0)
		}
		l.size = 0
	}
	n, err := l.file.Write(b)
	l.size += int64(n)
	return n, err
}

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Only lifecycle events and pre-sanitized health messages are written here.
// Network payloads, credentials and request URLs never enter this log.
type serviceLog struct {
	mu    sync.Mutex
	path  string
	file  *os.File
	size  int64
	limit int64
}

func openServiceLog(dir string) (*serviceLog, error) {
	dir = filepath.Join(dir, "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	l := &serviceLog{path: filepath.Join(dir, "service.log"), limit: 1 << 20}
	return l, l.open()
}

func (l *serviceLog) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.file, l.size = f, info.Size()
	return nil
}

func (l *serviceLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size+int64(len(p)) > l.limit && l.size > 0 {
		if err := l.file.Close(); err != nil {
			return 0, err
		}
		if err := os.Rename(l.path, l.path+".1"); err != nil {
			_ = l.open()
			return 0, err
		}
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.file.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *serviceLog) Close() error { l.mu.Lock(); defer l.mu.Unlock(); return l.file.Close() }

// The installer can verify collection without knowing the user's page password.
// Only local callers receive aggregate health, without domains or credentials.
func (a *App) serviceHealth(w http.ResponseWriter, r *http.Request) {
	if !loopbackCaller(r) {
		http.NotFound(w, r)
		return
	}
	ok := a.collectionHealthy(time.Now())
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	h, _ := diagnose(a.store.db, a.cfg.Correction.Mode, time.Now())
	json.NewEncoder(w).Encode(map[string]any{"ok": ok, "correction": h})
}

func loopbackCaller(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host).IsLoopback()
}

func (a *App) collectionHealthy(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.states["connections"].Connected && a.states["logs"].Connected &&
		a.states["storage"].Connected && now.Unix()-a.lastFrame["connections"] <= 30
}

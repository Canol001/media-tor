// Package activity keeps a short record of what was done on this server.
package activity

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"slices"
	"sync"
	"time"
)

// Entry is one thing someone did.
type Entry struct {
	Time   int64  `json:"time"` // seconds since 1970
	User   string `json:"user"`
	Action string `json:"action"`
	Detail string `json:"detail"`
	Error  string `json:"error,omitempty"` // empty if it worked
}

const (
	keep    = 500  // entries remembered
	rewrite = 2000 // lines in the file before it is shortened
	maxText = 300
)

// Log is safe for use by several goroutines.
type Log struct {
	mu      sync.Mutex
	path    string
	entries []Entry // oldest first
	lines   int
}

// Open reads the record kept in the file at path, which need not exist.
func Open(path string) (*Log, error) {
	l := &Log{path: path}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	scan := bufio.NewScanner(bytes.NewReader(raw))
	for scan.Scan() {
		l.lines++
		var e Entry
		// A line cut short by a crash is skipped.
		if json.Unmarshal(scan.Bytes(), &e) == nil {
			l.entries = append(l.entries, e)
		}
	}
	l.entries = l.entries[max(0, len(l.entries)-keep):]
	return l, scan.Err()
}

func clip(s string) string {
	if len(s) > maxText {
		return s[:maxText]
	}
	return s
}

// Add records an entry. Failing to save it is logged, never returned: the thing
// it describes has already happened.
func (l *Log) Add(e Entry) {
	e.Time = time.Now().Unix()
	e.User, e.Action, e.Detail, e.Error = clip(e.User), clip(e.Action), clip(e.Detail), clip(e.Error)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, e)
	l.entries = l.entries[max(0, len(l.entries)-keep):]
	if err := l.write(e); err != nil {
		log.Print("activity record: ", err)
	}
}

// write saves the newest entry. The caller holds l.mu.
func (l *Log) write(e Entry) error {
	list := []Entry{e}
	flags := os.O_APPEND
	if l.lines >= rewrite {
		list, flags, l.lines = l.entries, os.O_TRUNC, 0
	}
	var buffer bytes.Buffer
	for _, item := range list {
		if err := json.NewEncoder(&buffer).Encode(item); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|flags, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(buffer.Bytes())
	l.lines += len(list)
	return errors.Join(err, f.Close())
}

// List returns up to limit entries, newest first. An empty user means all.
func (l *Log) List(user string, limit int) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []Entry{}
	for _, e := range slices.Backward(l.entries) {
		if len(out) == limit {
			break
		}
		if user == "" || e.User == user {
			out = append(out, e)
		}
	}
	return out
}

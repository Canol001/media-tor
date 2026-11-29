package backup

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"sync"
)

// How much is asked about at once. The server accepts requests up to 64 KiB.
const (
	batchFiles = 200
	batchBytes = 48 << 10
)

// batches divides items so that no question is too long: paths can be long.
func batches(items []Item) [][]Item {
	var out [][]Item
	start, size := 0, 0
	for i, item := range items {
		raw, _ := json.Marshal(item) // strings and numbers cannot fail
		if i > start && (i-start == batchFiles || size+len(raw) > batchBytes) {
			out = append(out, items[start:i])
			start, size = i, 0
		}
		size += len(raw) + 1
	}
	return append(out, items[start:])
}

// Journal remembers which versions of which files are backed up, so that only
// new and changed ones are asked about.
type Journal struct {
	path string

	mu   sync.Mutex
	done map[string]version
	file *os.File
}

type version struct {
	Size     int64 `json:"s"`
	Modified int64 `json:"m"`
}

type line struct {
	Path string `json:"p"`
	version
}

// OpenJournal reads the journal at path, which need not exist.
func OpenJournal(path string) (*Journal, error) {
	j := &Journal{path: path, done: map[string]version{}}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return j, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	lines := 0
	scan := bufio.NewScanner(f)
	scan.Buffer(nil, 1<<20)
	for scan.Scan() {
		lines++
		var l line
		// A line cut short by a crash is skipped: that file is asked about again.
		if json.Unmarshal(scan.Bytes(), &l) == nil && l.Path != "" {
			j.done[l.Path] = l.version
		}
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	f.Close()
	if lines > 2*len(j.done)+1000 {
		return j, j.rewrite()
	}
	return j, nil
}

// rewrite drops the lines that newer ones have replaced.
func (j *Journal) rewrite() error {
	f, err := os.OpenFile(j.path+".new", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	encoder := json.NewEncoder(w)
	for path, v := range j.done {
		if err := encoder.Encode(line{path, v}); err != nil {
			f.Close()
			return err
		}
	}
	if err := errors.Join(w.Flush(), f.Close()); err != nil {
		return err
	}
	return os.Rename(j.path+".new", j.path)
}

// Has reports whether this version of the file is backed up.
func (j *Journal) Has(item Item) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	v, ok := j.done[item.Path]
	return ok && v == version{item.Size, item.Modified}
}

// Add records that this version of the file is backed up, unless the pass that
// found so has been stopped: after a new pairing it would not be true.
func (j *Journal) Add(ctx context.Context, item Item) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	// Reset follows the stopping of a pass, so this check, made while holding
	// the lock, keeps a stopped pass from writing after it.
	if ctx.Err() != nil {
		return nil
	}
	v := version{item.Size, item.Modified}
	if j.file == nil {
		f, err := os.OpenFile(j.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		j.file = f
	}
	raw, err := json.Marshal(line{item.Path, v})
	if err != nil {
		return err
	}
	if _, err := j.file.Write(append(raw, '\n')); err != nil {
		return err
	}
	j.done[item.Path] = v
	return nil
}

// Close finishes writing.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	return err
}

// Reset forgets everything, for a new pairing.
func (j *Journal) Reset() error {
	err := j.Close()
	j.mu.Lock()
	defer j.mu.Unlock()
	j.done = map[string]version{}
	if remove := os.Remove(j.path); remove != nil && !errors.Is(remove, fs.ErrNotExist) {
		err = errors.Join(err, remove)
	}
	return err
}

// Progress is how far a pass has got.
type Progress struct {
	Scanning bool   `json:"scanning"`
	Number   int    `json:"number"` // of the file being looked after
	Total    int    `json:"total"`  // files found to be new or changed
	File     string `json:"file"`
	Bytes    int64  `json:"bytes"` // of this file the server has
	Size     int64  `json:"size"`
}

// Result is what one pass did.
type Result struct {
	Total      int      `json:"total"` // new or changed files found
	Sent       int      `json:"sent"`
	Failed     int      `json:"failed"`
	OnlineOnly int      `json:"onlineOnly"`
	Problems   []string `json:"problems"`
	Address    string   `json:"-"` // where the server answered
}

func (r *Result) problem(text string) {
	if len(r.Problems) < maxProblems {
		r.Problems = append(r.Problems, text)
	}
}

// Run makes one pass: finds new and changed files and sends those the server
// lacks, newest first. A problem with one file is noted in the result; an error
// means the pass could not go on.
func Run(ctx context.Context, p Pairing, folders []Folder, journal *Journal, report func(Progress)) (Result, error) {
	var result Result
	defer journal.Close()
	report(Progress{Scanning: true})
	var pending []Item
	skipped, err := Scan(ctx, folders, func(item Item) {
		if !journal.Has(item) {
			pending = append(pending, item)
		}
	})
	result.OnlineOnly = skipped.OnlineOnly
	for _, path := range skipped.Unreadable {
		result.problem(path + ": cannot be read")
	}
	if err != nil {
		return result, err
	}
	result.Total = len(pending)
	if len(pending) == 0 {
		return result, nil
	}
	// What was just worked on matters most.
	slices.SortStableFunc(pending, func(a, b Item) int { return cmp.Compare(b.Modified, a.Modified) })

	// The server that worked last time is tried first.
	client, err := Connect(ctx, append([]string{p.Address}, p.Addresses...), p.Fingerprint, p.Token)
	if err != nil {
		return result, err
	}
	defer client.Close()
	client.Identify(p.Device)
	result.Address = client.Address()

	number := 0
	for _, items := range batches(pending) {
		missing, err := client.Missing(ctx, items)
		if err != nil {
			return result, err
		}
		for i, item := range items {
			number++
			if !slices.Contains(missing, i) {
				if err := journal.Add(ctx, item); err != nil {
					return result, err
				}
				continue
			}
			progress := Progress{Number: number, Total: result.Total, File: item.Local, Size: item.Size}
			report(progress)
			err := send(ctx, client, item, func(sent int64) {
				progress.Bytes = sent
				report(progress)
			})
			var refused *Refused
			var local fileError
			switch {
			case err == nil:
				result.Sent++
				// A file altered meanwhile is sent again next time.
				if info, err := os.Stat(item.Local); err == nil && info.Size() == item.Size && info.ModTime().UnixMilli() == item.Modified {
					if err := journal.Add(ctx, item); err != nil {
						return result, err
					}
				}
			case ctx.Err() != nil:
				return result, ctx.Err()
			case errors.As(err, &local):
				result.Failed++
				result.problem(item.Local + ": " + reason(local.error))
			case errors.As(err, &refused) && refused.Status != http.StatusUnauthorized &&
				refused.Status != http.StatusForbidden && refused.Status != http.StatusInsufficientStorage:
				result.Failed++
				result.problem(item.Local + ": " + refused.Message)
			default:
				return result, err
			}
		}
	}
	return result, nil
}

// CheckIn tells the server which computer holds this pairing, so that it can
// keep the same folder if the computer connects again. Nothing is sent.
func CheckIn(ctx context.Context, p Pairing) error {
	client, err := Connect(ctx, append([]string{p.Address}, p.Addresses...), p.Fingerprint, p.Token)
	if err != nil {
		return err
	}
	defer client.Close()
	client.Identify(p.Device)
	_, err = client.Missing(ctx, []Item{})
	return err
}

// reason explains a file problem without repeating the file's name.
func reason(err error) string {
	var path *fs.PathError
	if errors.As(err, &path) {
		return path.Err.Error()
	}
	return err.Error()
}

func send(ctx context.Context, client *Client, item Item, progress func(int64)) error {
	file, err := os.Open(item.Local)
	if err != nil {
		return fileError{err}
	}
	defer file.Close()
	return client.Upload(ctx, item, file, progress)
}

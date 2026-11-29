// Package drive stores each user's files as ordinary files and folders.
//
// Layout under the base directory:
//
//	<user>/files/      the user's folders and files
//	<user>/uploads/    unfinished uploads
//	<user>/trash/      deleted items, until restored or purged
//	<user>/thumbs/     small copies of pictures, made when first shown
//	<user>/tmp/        copies being made
//	<user>/stars.json  which items are starred
//
// All access goes through os.Root, so no path or symbolic link can reach
// outside the user's own directory.
package drive

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"mediator/internal/monitor"
)

var (
	ErrBadName = errors.New(`names cannot be empty, end in a space or dot, or contain \ / : * ? " < > |`)
	ErrExists  = errors.New("something with that name already exists")
	ErrIsDir   = errors.New("that is a folder")
	ErrIntoOwn = errors.New("a folder cannot be moved into itself")
)

// Entry describes one file or folder.
type Entry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Starred  bool      `json:"starred"`
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// Drive gives access to every user's files.
type Drive struct {
	base string

	// mu makes "check the name is free, then rename" a single step.
	mu sync.Mutex

	busyMu sync.Mutex
	busy   map[string]bool // uploads being written right now

	// Making thumbnails takes much memory and processor time, so only a few
	// are made at once.
	thumbSlots chan struct{}
	unpacking  chan struct{} // likewise for unpacking ZIP files

	// space reports the size of the disk holding the files and what is free.
	space func() (size, free uint64)
}

// New returns a drive rooted at base.
func New(base string) (*Drive, error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	return &Drive{base: base, busy: map[string]bool{}, thumbSlots: make(chan struct{}, 2), unpacking: make(chan struct{}, 1),
		space: func() (uint64, uint64) { return monitor.DiskSpace(base) }}, nil
}

// open returns the root of one user's directory, creating it if needed.
// user must already be a validated account name.
func (d *Drive) open(user string) (*os.Root, error) {
	base, err := os.OpenRoot(d.base)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	for _, dir := range []string{"files", "uploads", "trash", "thumbs", "tmp"} {
		if err := base.MkdirAll(user+"/"+dir, 0o700); err != nil {
			return nil, err
		}
	}
	return base.OpenRoot(user)
}

// Clean validates a slash-separated path. The empty string is the top folder.
func Clean(p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		return "", nil
	}
	for _, name := range strings.Split(p, "/") {
		if !validName(name) {
			return "", ErrBadName
		}
	}
	return p, nil
}

// validName rejects names that would break a Windows computer syncing the drive.
func validName(name string) bool {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) {
		return false
	}
	// Also rejects "." and "..".
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	if strings.ContainsAny(name, `\:*?"<>|`) || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	stem, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch strings.TrimRight(stem, " ") {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return false
	}
	return true
}

// inFiles converts a cleaned user path to a path inside the user's root.
func inFiles(p string) string { return path.Join("files", p) }

// target cleans a path that must name something below the top folder.
func target(p string) (string, error) {
	p, err := Clean(p)
	if err == nil && p == "" {
		err = ErrBadName
	}
	return p, err
}

// List returns the contents of a folder, folders first.
func (d *Drive) List(user, dir string) ([]Entry, error) {
	dir, err := Clean(dir)
	if err != nil {
		return nil, err
	}
	root, err := d.open(user)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	f, err := root.Open(inFiles(dir))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	found, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}

	stars, err := readStars(root)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(found))
	for _, item := range found {
		info, err := item.Info()
		if err != nil || !(info.IsDir() || info.Mode().IsRegular()) {
			continue
		}
		entries = append(entries, entry(path.Join(dir, info.Name()), info, stars))
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		if a.Dir != b.Dir {
			if a.Dir {
				return -1
			}
			return 1
		}
		return cmp.Or(
			strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			strings.Compare(a.Name, b.Name))
	})
	return entries, nil
}

// entry describes the item at the user path p.
func entry(p string, info fs.FileInfo, stars map[string]bool) Entry {
	e := Entry{Name: info.Name(), Path: p, Starred: stars[p], Dir: info.IsDir(), Modified: info.ModTime()}
	if !e.Dir {
		e.Size = info.Size()
	}
	return e
}

// Mkdir creates one new folder.
func (d *Drive) Mkdir(user, p string) error {
	p, err := target(p)
	if err != nil {
		return err
	}
	root, err := d.open(user)
	if err != nil {
		return err
	}
	defer root.Close()
	err = root.Mkdir(inFiles(p), 0o700)
	if errors.Is(err, fs.ErrExist) {
		return ErrExists
	}
	return err
}

// Move renames or moves a file or folder. It never overwrites.
func (d *Drive) Move(user, from, to string) error {
	from, err := target(from)
	if err != nil {
		return err
	}
	to, err = target(to)
	if err != nil {
		return err
	}
	if strings.HasPrefix(to, from+"/") {
		return ErrIntoOwn
	}
	root, err := d.open(user)
	if err != nil {
		return err
	}
	defer root.Close()

	d.mu.Lock()
	defer d.mu.Unlock()
	source, err := root.Lstat(inFiles(from))
	if err != nil {
		return err
	}
	if from == to {
		return nil
	}
	existing, err := root.Lstat(inFiles(to))
	switch {
	case err == nil:
		// On case-insensitive disks "a" -> "A" finds the source itself.
		if !strings.EqualFold(from, to) || !os.SameFile(source, existing) {
			return ErrExists
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := root.Rename(inFiles(from), inFiles(to)); err != nil {
		return err
	}
	return moveStars(root, from, to)
}

// Open opens a file for reading. The caller must close it.
func (d *Drive) Open(user, p string) (*os.File, fs.FileInfo, error) {
	p, err := target(p)
	if err != nil {
		return nil, nil, err
	}
	root, err := d.open(user)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	// Check the type first: opening a named pipe would block forever.
	info, err := root.Stat(inFiles(p))
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() {
		return nil, nil, ErrIsDir
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fs.ErrNotExist
	}
	f, err := root.Open(inFiles(p))
	if err != nil {
		return nil, nil, err
	}
	return f, info, nil
}

// HasCopy reports whether the file at p, or a "name (2)" copy of it, exists
// with the given size.
func (d *Drive) HasCopy(user, p string, size int64) (bool, error) {
	p, err := target(p)
	if err != nil {
		return false, err
	}
	root, err := d.open(user)
	if err != nil {
		return false, err
	}
	defer root.Close()
	dir, name := path.Split(p)
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	candidate := p
	for n := 2; n < 100; n++ {
		info, err := root.Stat(inFiles(candidate))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode().IsRegular() && info.Size() == size {
			return true, nil
		}
		candidate = fmt.Sprintf("%s%s (%d)%s", dir, stem, n, ext)
	}
	return false, nil
}

// HasVersion reports whether the file at p has this size and was last changed at
// this time, in milliseconds. A changed file of the same size is another version.
func (d *Drive) HasVersion(user, p string, size, modified int64) (bool, error) {
	p, err := target(p)
	if err != nil {
		return false, err
	}
	root, err := d.open(user)
	if err != nil {
		return false, err
	}
	defer root.Close()
	info, err := root.Stat(inFiles(p))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Disks keep times with different precision.
	apart := info.ModTime().UnixMilli() - modified
	return info.Mode().IsRegular() && info.Size() == size && apart > -2000 && apart < 2000, nil
}

// freeName returns p, or "name (2).ext" and so on if p is taken.
func freeName(root *os.Root, p string) (string, error) {
	dir, name := path.Split(p)
	ext := path.Ext(name)
	if ext == name { // ".profile" is a name, not an extension
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	candidate := p
	for n := 2; n < 10_000; n++ {
		_, err := root.Lstat(inFiles(candidate))
		if errors.Is(err, fs.ErrNotExist) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s%s (%d)%s", dir, stem, n, ext)
	}
	return "", ErrExists
}

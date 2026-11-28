package drive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

// Uploads arrive in chunks. Each one is two files in <user>/uploads:
// <id>.json says where it is going, <id>.part holds the bytes received so far.
// The size of the .part file is the resume point, so an upload survives
// dropped connections and server restarts.

var (
	ErrOffset   = errors.New("upload position does not match")
	ErrBusy     = errors.New("this upload is already being written")
	ErrTooLong  = errors.New("more data than the declared file size")
	ErrBadInput = errors.New("invalid upload request")
)

// Upload is the state of one upload.
type Upload struct {
	ID     string `json:"id"`
	Path   string `json:"path"` // final path once Done
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
	Done   bool   `json:"done"`

	keep    int64 // the date to give the file, in milliseconds; 0 for now
	replace bool
}

// UploadOption changes how an upload is stored.
type UploadOption int

// KeepDate gives the finished file the modification time it had at its source,
// so photos keep the date they were taken.
const KeepDate UploadOption = 1

// ReplaceOld stores the file under its name even if a file is there already,
// which is moved to the trash. Computers use it for files that were changed.
const ReplaceOld UploadOption = 2

type uploadMeta struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Keep int64  `json:"keep,omitempty"`

	Replace bool `json:"replace,omitempty"`
}

func metaFile(id string) string { return "uploads/" + id + ".json" }
func partFile(id string) string { return "uploads/" + id + ".part" }

func validID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == 16
}

// claim marks an upload as in use. It returns false if it already is.
func (d *Drive) claim(user, id string) (release func(), ok bool) {
	key := user + "/" + id
	d.busyMu.Lock()
	defer d.busyMu.Unlock()
	if d.busy[key] {
		return nil, false
	}
	d.busy[key] = true
	return func() {
		d.busyMu.Lock()
		defer d.busyMu.Unlock()
		delete(d.busy, key)
	}, true
}

// session opens the user's root and claims one upload.
func (d *Drive) session(user, id string) (*os.Root, func(), error) {
	if !validID(id) {
		return nil, nil, ErrBadInput
	}
	release, ok := d.claim(user, id)
	if !ok {
		return nil, nil, ErrBusy
	}
	root, err := d.open(user)
	if err != nil {
		release()
		return nil, nil, err
	}
	return root, func() { root.Close(); release() }, nil
}

// StartUpload begins an upload, or resumes one with the same destination,
// size and modification time.
func (d *Drive) StartUpload(user, dest string, size, modified int64, options ...UploadOption) (Upload, error) {
	dest, err := target(dest)
	if err != nil {
		return Upload{}, err
	}
	if size < 0 {
		return Upload{}, ErrBadInput
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%d", dest, size, modified))
	id := hex.EncodeToString(sum[:16])

	root, done, err := d.session(user, id)
	if err != nil {
		return Upload{}, err
	}
	defer done()

	u := Upload{ID: id, Path: dest, Size: size}
	if slices.Contains(options, KeepDate) && modified > 0 {
		u.keep = modified
	}
	u.replace = slices.Contains(options, ReplaceOld)
	info, err := root.Stat(partFile(id))
	switch {
	case err == nil && info.Size() <= size:
		u.Offset = info.Size()
	case err == nil || errors.Is(err, fs.ErrNotExist):
		if err := root.WriteFile(partFile(id), nil, 0o600); err != nil {
			return Upload{}, err
		}
	default:
		return Upload{}, err
	}
	raw, err := json.Marshal(uploadMeta{Path: dest, Size: size, Keep: u.keep, Replace: u.replace})
	if err != nil {
		return Upload{}, err
	}
	if err := root.WriteFile(metaFile(id), raw, 0o600); err != nil {
		return Upload{}, err
	}
	if u.Offset == size {
		return d.finish(root, u)
	}
	return u, nil
}

func load(root *os.Root, id string) (Upload, error) {
	raw, err := root.ReadFile(metaFile(id))
	if err != nil {
		return Upload{}, err
	}
	var m uploadMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return Upload{}, err
	}
	info, err := root.Stat(partFile(id))
	if err != nil {
		return Upload{}, err
	}
	return Upload{ID: id, Path: m.Path, Size: m.Size, Offset: info.Size(), keep: m.Keep, replace: m.Replace}, nil
}

// UploadStatus reports how much of an upload has arrived.
func (d *Drive) UploadStatus(user, id string) (Upload, error) {
	root, done, err := d.session(user, id)
	if err != nil {
		return Upload{}, err
	}
	defer done()
	return load(root, id)
}

// WriteChunk appends data at offset, which must equal the bytes already stored.
// The file moves into place when the last byte arrives.
func (d *Drive) WriteChunk(user, id string, offset int64, data io.Reader) (Upload, error) {
	root, done, err := d.session(user, id)
	if err != nil {
		return Upload{}, err
	}
	defer done()

	u, err := load(root, id)
	if err != nil {
		return Upload{}, err
	}
	if offset != u.Offset {
		return u, ErrOffset
	}
	f, err := root.OpenFile(partFile(id), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return u, err
	}
	defer f.Close()

	// If the connection drops, whatever arrived is kept for resuming.
	n, err := io.Copy(f, io.LimitReader(data, u.Size-u.Offset))
	u.Offset += n
	if err != nil {
		return u, err
	}
	if u.Offset < u.Size {
		return u, f.Close()
	}
	if extra, _ := data.Read(make([]byte, 1)); extra > 0 {
		if err := f.Close(); err != nil {
			return u, err
		}
		u.Offset = offset
		if err := truncate(root, partFile(id), offset); err != nil {
			return u, err
		}
		return u, ErrTooLong
	}
	if err := f.Sync(); err != nil {
		return u, err
	}
	if err := f.Close(); err != nil {
		return u, err
	}
	return d.finish(root, u)
}

// truncate shortens a file. Windows does not allow it on append handles.
func truncate(root *os.Root, name string, size int64) error {
	f, err := root.OpenFile(name, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = f.Truncate(size)
	return errors.Join(err, f.Close())
}

// finish moves a complete upload to its destination. Nothing is overwritten:
// the name is changed, or with ReplaceOld the file there moves to the trash.
func (d *Drive) finish(root *os.Root, u Upload) (Upload, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if dir := path.Dir(u.Path); dir != "." {
		if err := root.MkdirAll(inFiles(dir), 0o700); err != nil {
			return u, err
		}
	}
	var stars []string
	if u.replace {
		// A folder of the same name stays, and the file gets another name.
		if info, err := root.Lstat(inFiles(u.Path)); err == nil && info.Mode().IsRegular() {
			var err error
			if _, stars, err = moveToTrash(root, u.Path); err != nil {
				return u, err
			}
		}
	}
	final, err := freeName(root, u.Path)
	if err != nil {
		return u, err
	}
	if err := root.Rename(partFile(u.ID), inFiles(final)); err != nil {
		return u, err
	}
	// A star belongs to the file's name, so the new version keeps it.
	_ = putStars(root, final, stars)
	if u.keep > 0 {
		// Failing only means the file shows today's date.
		_ = root.Chtimes(inFiles(final), time.Now(), time.UnixMilli(u.keep))
	}
	// A leftover .json is harmless and is removed by CleanUploads.
	_ = root.Remove(metaFile(u.ID))
	u.Path, u.Done = final, true
	return u, nil
}

// CancelUpload discards an unfinished upload.
func (d *Drive) CancelUpload(user, id string) error {
	root, done, err := d.session(user, id)
	if err != nil {
		return err
	}
	defer done()
	return discard(root, id)
}

func discard(root *os.Root, id string) error {
	var errs []error
	for _, name := range []string{partFile(id), metaFile(id)} {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Cleanup removes what has been left lying around: abandoned uploads and
// copies, old trash and unused thumbnails.
func (d *Drive) Cleanup() error {
	const week = 7 * 24 * time.Hour
	return errors.Join(
		d.CleanUploads(week),
		d.CleanTrash(TrashKept),
		d.cleanOld("tmp", week),
		d.cleanOld("thumbs", 90*24*time.Hour),
	)
}

// cleanOld removes everything in one of each user's folders older than maxAge.
func (d *Drive) cleanOld(dir string, maxAge time.Duration) error {
	return d.eachUser(func(root *os.Root) error {
		found, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			return err
		}
		var errs []error
		for _, item := range found {
			if info, err := item.Info(); err == nil && time.Since(info.ModTime()) > maxAge {
				errs = append(errs, root.RemoveAll(dir+"/"+item.Name()))
			}
		}
		return errors.Join(errs...)
	})
}

// eachUser calls f with the root of every user's directory.
func (d *Drive) eachUser(f func(*os.Root) error) error {
	users, err := os.ReadDir(d.base)
	if err != nil {
		return err
	}
	var errs []error
	for _, user := range users {
		if !user.IsDir() {
			continue
		}
		root, err := d.open(user.Name())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, f(root))
		root.Close()
	}
	return errors.Join(errs...)
}

// CleanUploads removes uploads that have received nothing for maxAge.
func (d *Drive) CleanUploads(maxAge time.Duration) error {
	users, err := os.ReadDir(d.base)
	if err != nil {
		return err
	}
	var errs []error
	for _, user := range users {
		if !user.IsDir() {
			continue
		}
		root, err := d.open(user.Name())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		found, err := fs.ReadDir(root.FS(), "uploads")
		root.Close()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, item := range found {
			id, _, _ := strings.Cut(item.Name(), ".")
			root, done, err := d.session(user.Name(), id)
			if err != nil {
				continue // in use, or not one of ours
			}
			info, err := root.Stat(partFile(id))
			if errors.Is(err, fs.ErrNotExist) {
				info, err = root.Stat(metaFile(id))
			}
			if err == nil && time.Since(info.ModTime()) > maxAge {
				errs = append(errs, discard(root, id))
			}
			done()
		}
	}
	return errors.Join(errs...)
}

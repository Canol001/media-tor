package drive

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"time"
)

// Each trashed item is a folder, trash/<id>, holding the item itself and
// meta.json, which says where it came from.

// TrashKept is how long items stay in the trash.
const TrashKept = 30 * 24 * time.Hour

// TrashItem is something in the trash.
type TrashItem struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Path    string    `json:"path"` // where it was
	Dir     bool      `json:"dir"`
	Size    int64     `json:"size"`
	Deleted time.Time `json:"deleted"`
}

type trashMeta struct {
	Path    string    `json:"path"`
	Dir     bool      `json:"dir"`
	Size    int64     `json:"size"`
	Deleted time.Time `json:"deleted"`
	Stars   []string  `json:"stars"`
}

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func readMeta(root *os.Root, id string) (trashMeta, error) {
	var m trashMeta
	if !validID(id) {
		return m, ErrBadInput
	}
	raw, err := root.ReadFile("trash/" + id + "/meta.json")
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	_, err = target(m.Path)
	return m, err
}

// treeSize adds up the files at and below name.
func treeSize(root *os.Root, name string) (total int64) {
	_ = fs.WalkDir(root.FS(), name, func(_ string, item fs.DirEntry, err error) error {
		if err == nil && item.Type().IsRegular() {
			if info, err := item.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil // what cannot be read is not counted
	})
	return total
}

// Trash moves a file or folder to the trash and returns its ID there.
func (d *Drive) Trash(user, p string) (string, error) {
	p, err := target(p)
	if err != nil {
		return "", err
	}
	root, err := d.open(user)
	if err != nil {
		return "", err
	}
	defer root.Close()

	d.mu.Lock()
	defer d.mu.Unlock()
	id, _, err := moveToTrash(root, p)
	return id, err
}

// moveToTrash moves the item at p, a cleaned path, and returns its ID in the
// trash and the stars it had. The caller holds d.mu.
func moveToTrash(root *os.Root, p string) (string, []string, error) {
	info, err := root.Lstat(inFiles(p))
	if err != nil {
		return "", nil, err
	}
	m := trashMeta{Path: p, Dir: info.IsDir(), Size: treeSize(root, inFiles(p)), Deleted: time.Now()}
	if m.Stars, err = takeStars(root, p); err != nil {
		return "", nil, err
	}
	id := newID()
	err = func() error {
		if err := root.Mkdir("trash/"+id, 0o700); err != nil {
			return err
		}
		raw, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if err := root.WriteFile("trash/"+id+"/meta.json", raw, 0o600); err != nil {
			return err
		}
		return root.Rename(inFiles(p), "trash/"+id+"/item")
	}()
	if err != nil {
		// The item has not moved: undo the rest.
		return "", nil, errors.Join(err, root.RemoveAll("trash/"+id), putStars(root, p, m.Stars))
	}
	return id, m.Stars, nil
}

// TrashList returns the trash, most recently deleted first.
func (d *Drive) TrashList(user string) ([]TrashItem, error) {
	root, err := d.open(user)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	found, err := fs.ReadDir(root.FS(), "trash")
	if err != nil {
		return nil, err
	}
	items := []TrashItem{}
	for _, f := range found {
		m, err := readMeta(root, f.Name())
		if err != nil {
			continue
		}
		items = append(items, TrashItem{
			ID: f.Name(), Name: path.Base(m.Path), Path: m.Path,
			Dir: m.Dir, Size: m.Size, Deleted: m.Deleted,
		})
	}
	slices.SortFunc(items, func(a, b TrashItem) int { return b.Deleted.Compare(a.Deleted) })
	return items, nil
}

// Restore puts an item back where it was, creating folders as needed and never
// overwriting. It returns the path it now has.
func (d *Drive) Restore(user, id string) (string, error) {
	root, err := d.open(user)
	if err != nil {
		return "", err
	}
	defer root.Close()

	d.mu.Lock()
	defer d.mu.Unlock()
	m, err := readMeta(root, id)
	if err != nil {
		return "", err
	}
	if dir := path.Dir(m.Path); dir != "." {
		if err := root.MkdirAll(inFiles(dir), 0o700); err != nil {
			return "", err
		}
	}
	final, err := freeName(root, m.Path)
	if err != nil {
		return "", err
	}
	if err := root.Rename("trash/"+id+"/item", inFiles(final)); err != nil {
		return "", err
	}
	return final, errors.Join(putStars(root, final, m.Stars), root.RemoveAll("trash/"+id))
}

// Purge permanently deletes one item in the trash.
func (d *Drive) Purge(user, id string) error {
	root, err := d.open(user)
	if err != nil {
		return err
	}
	defer root.Close()
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := readMeta(root, id); err != nil {
		return err
	}
	return root.RemoveAll("trash/" + id)
}

// EmptyTrash permanently deletes everything in the trash.
func (d *Drive) EmptyTrash(user string) error {
	items, err := d.TrashList(user)
	if err != nil {
		return err
	}
	var errs []error
	for _, item := range items {
		if err := d.Purge(user, item.ID); !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// CleanTrash purges items deleted more than maxAge ago.
func (d *Drive) CleanTrash(maxAge time.Duration) error {
	return d.eachUser(func(root *os.Root) error {
		found, err := fs.ReadDir(root.FS(), "trash")
		if err != nil {
			return err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		var errs []error
		for _, f := range found {
			// Anything unreadable is left alone rather than destroyed.
			if m, err := readMeta(root, f.Name()); err == nil && time.Since(m.Deleted) > maxAge {
				errs = append(errs, root.RemoveAll("trash/"+f.Name()))
			}
		}
		return errors.Join(errs...)
	})
}

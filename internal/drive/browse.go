package drive

import (
	"cmp"
	"context"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"mediator/internal/monitor"
)

// byName orders folders first, then names without regard to case.
func byName(a, b Entry) int {
	if a.Dir != b.Dir {
		if a.Dir {
			return -1
		}
		return 1
	}
	return cmp.Or(
		strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
		strings.Compare(a.Path, b.Path))
}

// walk visits every file and folder of a user. It skips what cannot be read.
func walk(ctx context.Context, root *os.Root, visit func(p string, item fs.DirEntry)) error {
	return fs.WalkDir(root.FS(), "files", func(name string, item fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p, below := strings.CutPrefix(name, "files/")
		if err != nil || !below || !(item.IsDir() || item.Type().IsRegular()) {
			return nil
		}
		visit(p, item)
		return nil
	})
}

// Search finds items whose name contains query, ignoring case. truncated
// reports that more than limit matched.
func (d *Drive) Search(ctx context.Context, user, query string, limit int) (found []Entry, truncated bool, err error) {
	return d.SearchIn(ctx, user, "", query, limit)
}

// SearchIn is Search limited to what lies in the folder dir.
func (d *Drive) SearchIn(ctx context.Context, user, dir, query string, limit int) (found []Entry, truncated bool, err error) {
	dir, err = Clean(dir)
	if err != nil {
		return nil, false, err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	found = []Entry{}
	if query == "" {
		return found, false, nil
	}
	root, err := d.open(user)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	stars, err := readStars(root)
	if err != nil {
		return nil, false, err
	}
	err = walk(ctx, root, func(p string, item fs.DirEntry) {
		if dir != "" && !strings.HasPrefix(p, dir+"/") || !strings.Contains(strings.ToLower(item.Name()), query) {
			return
		}
		if len(found) >= limit {
			truncated = true
		} else if info, err := item.Info(); err == nil {
			found = append(found, entry(p, info, stars))
		}
	})
	slices.SortFunc(found, byName)
	return found, truncated, err
}

// Files lists every file in the folder dir and in the folders below it, in
// order. truncated reports that there are more than limit.
func (d *Drive) Files(ctx context.Context, user, dir string, limit int) (found []Entry, truncated bool, err error) {
	dir, err = Clean(dir)
	if err != nil {
		return nil, false, err
	}
	root, err := d.open(user)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	info, err := root.Stat(path.Join("files", dir))
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		return nil, false, ErrBadInput
	}
	found = []Entry{}
	err = walk(ctx, root, func(p string, item fs.DirEntry) {
		if item.IsDir() || dir != "" && !strings.HasPrefix(p, dir+"/") {
			return
		}
		if len(found) >= limit {
			truncated = true
		} else if info, err := item.Info(); err == nil {
			found = append(found, entry(p, info, nil))
		}
	})
	return found, truncated, err
}

// Recent returns the most recently changed files, newest first.
func (d *Drive) Recent(ctx context.Context, user string, limit int) ([]Entry, error) {
	root, err := d.open(user)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	stars, err := readStars(root)
	if err != nil {
		return nil, err
	}
	found := []Entry{}
	newest := func() {
		slices.SortFunc(found, func(a, b Entry) int { return b.Modified.Compare(a.Modified) })
		found = found[:min(len(found), limit)]
	}
	err = walk(ctx, root, func(p string, item fs.DirEntry) {
		if item.IsDir() {
			return
		}
		if info, err := item.Info(); err == nil {
			found = append(found, entry(p, info, stars))
		}
		if len(found) >= 4*limit { // keeps memory small on large drives
			newest()
		}
	})
	newest()
	return found, err
}

// Usage says how much space is taken.
type Usage struct {
	Used  int64  `json:"used"`  // by the user's files
	Trash int64  `json:"trash"` // by the user's trash
	Total uint64 `json:"total"` // size of the disk, 0 if unknown
	Free  uint64 `json:"free"`
}

// Usage measures the space a user takes and what is left on the disk.
func (d *Drive) Usage(user string) (Usage, error) {
	root, err := d.open(user)
	if err != nil {
		return Usage{}, err
	}
	defer root.Close()
	u := Usage{Used: treeSize(root, "files"), Trash: treeSize(root, "trash")}
	u.Total, u.Free = monitor.DiskSpace(d.base)
	return u, nil
}

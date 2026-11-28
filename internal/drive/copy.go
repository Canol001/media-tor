package drive

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// ErrTooMany refuses requests naming too many items at once.
var ErrTooMany = errors.New("too many items selected")

const maxZipItems = 2000

// Copy duplicates a file or folder to the path to, or a free name like it. It
// returns the path of the copy.
func (d *Drive) Copy(ctx context.Context, user, from, to string) (string, error) {
	from, err := target(from)
	if err != nil {
		return "", err
	}
	to, err = target(to)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(to, from+"/") {
		return "", ErrIntoOwn
	}
	root, err := d.open(user)
	if err != nil {
		return "", err
	}
	defer root.Close()

	// The copy is built aside, so a half-finished one is never visible.
	staging := "tmp/" + newID()
	defer root.RemoveAll(staging)
	err = fs.WalkDir(root.FS(), inFiles(from), func(name string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dest := staging + strings.TrimPrefix(name, inFiles(from))
		switch {
		case item.IsDir():
			return root.Mkdir(dest, 0o700)
		case item.Type().IsRegular():
			return copyFile(ctx, root, name, dest)
		}
		return nil
	})
	if err != nil {
		return "", err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	final, err := freeName(root, to)
	if err != nil {
		return "", err
	}
	return final, root.Rename(staging, inFiles(final))
}

// stopReader makes a long copy give up when its request is cancelled.
type stopReader struct {
	ctx  context.Context
	from io.Reader
}

func (r stopReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.from.Read(p)
}

func copyFile(ctx context.Context, root *os.Root, from, to string) error {
	in, err := root.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, stopReader{ctx, in})
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}

// Zip is a set of items ready to be sent as one ZIP file.
type Zip struct {
	Name  string
	root  *os.Root
	items []string
}

// PrepareZip checks the items exist. Call Write, then Close.
func (d *Drive) PrepareZip(user string, paths []string) (*Zip, error) {
	if len(paths) == 0 {
		return nil, ErrBadInput
	}
	if len(paths) > maxZipItems {
		return nil, ErrTooMany
	}
	root, err := d.open(user)
	if err != nil {
		return nil, err
	}
	z := &Zip{Name: "files.zip", root: root}
	for _, p := range paths {
		p, err := target(p)
		if err == nil {
			_, err = root.Stat(inFiles(p))
		}
		if err != nil {
			root.Close()
			return nil, err
		}
		z.items = append(z.items, p)
	}
	if len(z.items) == 1 {
		z.Name = path.Base(z.items[0]) + ".zip"
	}
	return z, nil
}

// Close releases the user's folder.
func (z *Zip) Close() { z.root.Close() }

// Write streams the archive. Files are stored without compression: photos and
// videos do not shrink, and an old processor would only slow the download.
func (z *Zip) Write(ctx context.Context, w io.Writer) error {
	archive := zip.NewWriter(w)
	taken := map[string]bool{}
	for _, item := range z.items {
		// Items from different folders may share a name.
		name := path.Base(item)
		ext := path.Ext(name)
		for n := 2; taken[strings.ToLower(name)]; n++ {
			base := path.Base(item)
			name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(base, ext), n, ext)
		}
		taken[strings.ToLower(name)] = true

		err := fs.WalkDir(z.root.FS(), inFiles(item), func(found string, f fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !(f.IsDir() || f.Type().IsRegular()) {
				return nil
			}
			info, err := f.Info()
			if err != nil {
				return err
			}
			header := &zip.FileHeader{
				Name:     name + strings.TrimPrefix(found, inFiles(item)),
				Method:   zip.Store,
				Modified: info.ModTime(),
			}
			if f.IsDir() {
				header.Name += "/"
				_, err := archive.CreateHeader(header)
				return err
			}
			in, err := z.root.Open(found)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := archive.CreateHeader(header)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, stopReader{ctx, in})
			return err
		})
		if err != nil {
			return err
		}
	}
	return archive.Close()
}

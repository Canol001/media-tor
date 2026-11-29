package drive

// Looking inside ZIP files, and taking files out of them. A ZIP file may come
// from anywhere, so nothing in it is trusted: names cannot lead outside the
// chosen folder, sizes are checked against what is really there and against the
// room left on the disk, and nothing already stored is overwritten.

import (
	"archive/zip"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrNotArchive = errors.New("this file cannot be read as a ZIP file")
	ErrLocked     = errors.New("it is protected by a password, or packed in a way that cannot be unpacked here")
	ErrDamaged    = errors.New("the ZIP file is damaged")
	ErrNoRoom     = errors.New("there is not enough room on the disk to unpack this")
)

const (
	maxListed    = 20_000    // names shown from one ZIP file
	maxExtracted = 50_000    // files taken out at once
	spareRoom    = 512 << 20 // left free on the disk after unpacking
	maxPacked    = 1 << 50   // sizes beyond this are nonsense
)

// Packed is one file or folder inside a ZIP file.
type Packed struct {
	Path     string    `json:"path"` // inside the ZIP file
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"` // unpacked
	Modified time.Time `json:"modified"`
	Locked   bool      `json:"locked,omitempty"` // cannot be unpacked here
}

// Archive describes what is inside a ZIP file.
type Archive struct {
	Entries   []Packed `json:"entries"`
	Files     int      `json:"files"`
	Size      int64    `json:"size"` // unpacked
	Truncated bool     `json:"truncated"`
}

// zipFile is an opened ZIP file with its contents under safe names.
type zipFile struct {
	source *os.File
	files  map[string]*zip.File // by safe path; nil for a folder
	names  []string             // safe paths, in order
}

func (z *zipFile) Close() error { return z.source.Close() }

// safeName makes one name of a path acceptable.
func safeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`\:*?"<>|/`, r) {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(name, "_"))
	if len(name) > 240 {
		extension := path.Ext(name)
		if len(extension) > 20 {
			extension = ""
		}
		stem := name[:240-len(extension)]
		for !utf8.ValidString(stem) {
			stem = stem[:len(stem)-1]
		}
		name = stem + extension
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		name = name[:len(name)-1] + "_"
	}
	if !validName(name) {
		name = "_" + name
	}
	return name
}

// packedPath turns a name found in a ZIP file into a safe path, or "" for one
// that must be left out because it points elsewhere.
func packedPath(raw string) string {
	var parts []string
	// Some programs on Windows write backslashes.
	for _, part := range strings.Split(strings.ReplaceAll(raw, `\`, "/"), "/") {
		switch part {
		case "", ".":
		case "..":
			return ""
		default:
			parts = append(parts, safeName(part))
		}
	}
	return strings.Join(parts, "/")
}

func (d *Drive) openZip(user, p string) (*zipFile, error) {
	source, info, err := d.Open(user, p)
	if err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(source, info.Size())
	// Unsafe names are dealt with below, so they are no reason to give up.
	if err != nil && !(errors.Is(err, zip.ErrInsecurePath) && reader != nil) {
		source.Close()
		return nil, ErrNotArchive
	}
	z := &zipFile{source: source, files: map[string]*zip.File{}}
	for _, f := range reader.File {
		name := packedPath(f.Name)
		mode := f.Mode()
		isDir := mode.IsDir() || strings.HasSuffix(f.Name, "/") || strings.HasSuffix(f.Name, `\`)
		// Links and other special entries are left out.
		if name == "" || !isDir && !mode.IsRegular() || f.UncompressedSize64 > maxPacked {
			continue
		}
		if _, seen := z.files[name]; seen {
			continue
		}
		if isDir {
			f = nil
		}
		z.files[name] = f
		z.names = append(z.names, name)
	}
	slices.Sort(z.names)
	return z, nil
}

func locked(f *zip.File) bool {
	return f.Flags&0x1 != 0 || f.Method != zip.Store && f.Method != zip.Deflate
}

// ListArchive says what is inside the ZIP file at p.
func (d *Drive) ListArchive(user, p string) (Archive, error) {
	a := Archive{Entries: []Packed{}}
	z, err := d.openZip(user, p)
	if err != nil {
		return a, err
	}
	defer z.Close()
	for _, name := range z.names {
		f := z.files[name]
		item := Packed{Path: name, Dir: f == nil}
		if f != nil {
			item.Size, item.Modified, item.Locked = int64(f.UncompressedSize64), f.Modified, locked(f)
			a.Files++
			a.Size += item.Size
		}
		if len(a.Entries) < maxListed {
			a.Entries = append(a.Entries, item)
		} else {
			a.Truncated = true
		}
	}
	return a, nil
}

// exact reads exactly the size a ZIP file declares for one of its files, and
// fails if there is more or less, or the content is damaged.
type exact struct {
	r    io.Reader
	left int64
}

func (e *exact) Read(b []byte) (int, error) {
	n, err := e.r.Read(b)
	e.left -= int64(n)
	switch {
	case e.left < 0:
		return 0, ErrDamaged
	case err == io.EOF && e.left > 0:
		return n, ErrDamaged
	case errors.Is(err, zip.ErrChecksum), errors.Is(err, zip.ErrFormat), errors.Is(err, io.ErrUnexpectedEOF):
		return n, ErrDamaged
	case err != nil && err != io.EOF && !errors.Is(err, fs.ErrClosed):
		// Anything else from unpacking means the packed data is wrong.
		var onDisk *fs.PathError
		if !errors.As(err, &onDisk) {
			return n, ErrDamaged
		}
	}
	return n, err
}

type packedReader struct {
	io.Reader
	close func() error
}

func (p packedReader) Close() error { return p.close() }

// OpenPacked opens one file inside the ZIP file at p. The caller must close it.
func (d *Drive) OpenPacked(user, p, inner string) (io.ReadCloser, Packed, error) {
	var none Packed
	z, err := d.openZip(user, p)
	if err != nil {
		return nil, none, err
	}
	f := z.files[inner]
	switch {
	case f == nil:
		z.Close()
		return nil, none, fs.ErrNotExist
	case locked(f):
		z.Close()
		return nil, none, ErrLocked
	}
	content, err := f.Open()
	if err != nil {
		z.Close()
		return nil, none, ErrDamaged
	}
	info := Packed{Path: inner, Size: int64(f.UncompressedSize64), Modified: f.Modified}
	return packedReader{&exact{content, info.Size}, func() error { return errors.Join(content.Close(), z.Close()) }}, info, nil
}

// Extracted is the outcome of taking files out of a ZIP file.
type Extracted struct {
	Path    string `json:"path"` // of what was made
	Files   int    `json:"files"`
	Skipped int    `json:"skipped"` // locked, or clashing with another entry
}

// taken is one entry to unpack.
type taken struct {
	to   string // below the staging folder
	file *zip.File
}

// Extract unpacks from the ZIP file at p the file or folder named inner, or
// everything if inner is empty, into the folder that holds the ZIP file. Nothing
// appears there until all of it has been unpacked, and nothing is overwritten.
func (d *Drive) Extract(ctx context.Context, user, p, inner string) (Extracted, error) {
	var none Extracted
	p, err := target(p)
	if err != nil {
		return none, err
	}
	// One at a time: unpacking is heavy work for a small computer.
	select {
	case d.unpacking <- struct{}{}:
		defer func() { <-d.unpacking }()
	case <-ctx.Done():
		return none, ctx.Err()
	}
	z, err := d.openZip(user, p)
	if err != nil {
		return none, err
	}
	defer z.Close()

	// What to take out, and under which names.
	var chosen []taken
	var name string // of the result
	single, isFile := z.files[inner]
	switch {
	case inner == "":
		name = path.Base(p)
		if stem := strings.TrimSuffix(name, path.Ext(name)); stem != "" && stem != name {
			name = stem
		} else {
			name += " files"
		}
		name = safeName(name)
		for _, n := range z.names {
			chosen = append(chosen, taken{n, z.files[n]})
		}
	case isFile && single != nil:
		if locked(single) {
			return none, ErrLocked
		}
		name = path.Base(inner)
		chosen = []taken{{name, single}}
	default:
		// A folder, whether or not the ZIP file lists it by itself.
		name = path.Base(inner)
		for _, n := range z.names {
			if rest, ok := strings.CutPrefix(n, inner+"/"); ok {
				chosen = append(chosen, taken{path.Join(name, rest), z.files[n]})
			}
		}
		if _, listed := z.files[inner]; len(chosen) == 0 && !listed {
			return none, fs.ErrNotExist
		}
	}
	var total int64
	files := 0
	for _, c := range chosen {
		if c.file != nil && !locked(c.file) {
			files++
			total += int64(c.file.UncompressedSize64)
			if total > maxPacked {
				return none, ErrNoRoom
			}
		}
	}
	if files > maxExtracted || len(chosen) > 2*maxExtracted {
		return none, ErrTooMany
	}
	if size, free := d.space(); size > 0 && uint64(total)+spareRoom > free {
		return none, ErrNoRoom
	}

	root, err := d.open(user)
	if err != nil {
		return none, err
	}
	defer root.Close()
	staging := "tmp/" + newID()
	if err := root.Mkdir(staging, 0o700); err != nil {
		return none, err
	}
	defer root.RemoveAll(staging) // whatever has not been moved into place

	result := Extracted{}
	// A single folder exists even if it is empty.
	if inner != "" && (single == nil) {
		if err := root.MkdirAll(staging+"/"+name, 0o700); err != nil {
			return none, err
		}
	}
	for _, c := range chosen {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		to := staging + "/" + c.to
		if c.file == nil {
			if err := root.MkdirAll(to, 0o700); err != nil {
				result.Skipped++ // a file has the same name
			}
			continue
		}
		if locked(c.file) {
			result.Skipped++
			continue
		}
		if err := root.MkdirAll(path.Dir(to), 0o700); err != nil {
			result.Skipped++
			continue
		}
		err := unpack(ctx, root, to, c.file)
		if errors.Is(err, fs.ErrExist) {
			result.Skipped++ // names differing only in ways that were cleaned away
			continue
		}
		if err != nil {
			return none, err
		}
		result.Files++
	}
	if result.Files == 0 && result.Skipped > 0 {
		return none, ErrLocked
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	final, err := freeName(root, path.Join(path.Dir(p), name))
	if err != nil {
		return none, err
	}
	from := staging
	if inner != "" {
		from = staging + "/" + name
	}
	if err := root.Rename(from, inFiles(final)); err != nil {
		return none, err
	}
	result.Path = final
	return result, nil
}

// unpack writes one packed file to a new file at to.
func unpack(ctx context.Context, root *os.Root, to string, f *zip.File) error {
	content, err := f.Open()
	if err != nil {
		return ErrDamaged
	}
	defer content.Close()
	out, err := root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, &stoppable{ctx, &exact{content, int64(f.UncompressedSize64)}})
	if err = cmp.Or(err, out.Close()); err != nil {
		out.Close()
		return err
	}
	if f.Modified.Year() >= 1980 {
		// Failing only means the file shows today's date.
		_ = root.Chtimes(to, time.Now(), f.Modified)
	}
	return nil
}

// stoppable stops reading when the person gives up waiting.
type stoppable struct {
	ctx context.Context
	r   io.Reader
}

func (s *stoppable) Read(b []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.r.Read(b)
}

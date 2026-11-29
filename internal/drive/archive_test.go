package drive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type member struct {
	name, content string
	method        uint16
	flags         uint16
	mode          fs.FileMode
}

var then = time.Date(2023, 4, 5, 6, 7, 8, 0, time.UTC)

func archive(t *testing.T, members ...member) []byte {
	t.Helper()
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for _, m := range members {
		h := &zip.FileHeader{Name: m.name, Method: m.method, Flags: m.flags, Modified: then}
		if m.mode != 0 {
			h.SetMode(m.mode)
		}
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, m.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func setUp(t *testing.T, files map[string][]byte) (*Drive, string) {
	t.Helper()
	base := t.TempDir()
	d, err := New(base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.List("ann", ""); err != nil {
		t.Fatal(err)
	}
	top := filepath.Join(base, "ann", "files")
	for name, content := range files {
		path := filepath.Join(top, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return d, top
}

// tree lists every file and folder below dir.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		name, _ := filepath.Rel(dir, p)
		if e.IsDir() {
			name += "/"
		}
		out = append(out, filepath.ToSlash(name))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestArchive(t *testing.T) {
	ctx := context.Background()
	packed := archive(t,
		member{name: "docs/", method: zip.Store},
		member{name: "docs/a.txt", content: "alpha", method: zip.Deflate},
		member{name: "docs/deep/b.txt", content: strings.Repeat("b", 100_000), method: zip.Deflate},
		member{name: "top.txt", content: "top", method: zip.Store},
		member{name: "empty/", method: zip.Store},
		member{name: `win\style.txt`, content: "w", method: zip.Store},
		member{name: "what?:<now>.txt", content: "q", method: zip.Store},
		member{name: "CON.txt", content: "c", method: zip.Store},
		member{name: "secret.txt", content: "xxxx", method: zip.Store, flags: 1},
		// All of these try to get out, or are not files.
		member{name: "../outside.txt", content: "bad", method: zip.Store},
		member{name: "docs/../../outside2.txt", content: "bad", method: zip.Store},
		member{name: "/etc/rooted.txt", content: "kept inside", method: zip.Store},
		member{name: "link", content: "/etc/passwd", method: zip.Store, mode: fs.ModeSymlink | 0o777},
	)
	d, top := setUp(t, map[string][]byte{"box/Stuff.zip": packed, "box/top.txt": []byte("mine"), "no.zip": []byte("not a zip")})

	a, err := d.ListArchive("ann", "box/Stuff.zip")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range a.Entries {
		name := e.Path
		if e.Dir {
			name += "/"
		}
		if e.Locked {
			name += " (locked)"
		}
		names = append(names, name)
	}
	want := []string{"_CON.txt", "docs/", "docs/a.txt", "docs/deep/b.txt", "empty/", "etc/rooted.txt",
		"secret.txt (locked)", "top.txt", "what___now_.txt", "win/style.txt"}
	if !slices.Equal(names, want) || a.Files != 8 || a.Truncated {
		t.Fatalf("%d files: %q", a.Files, names)
	}
	if _, err := d.ListArchive("ann", "no.zip"); !errors.Is(err, ErrNotArchive) {
		t.Fatal(err)
	}
	if _, err := d.ListArchive("ann", "box"); !errors.Is(err, ErrIsDir) {
		t.Fatal(err)
	}
	if _, err := d.ListArchive("ann", "../ann/files/box/Stuff.zip"); err == nil {
		t.Fatal("left the user's files")
	}

	r, info, err := d.OpenPacked("ann", "box/Stuff.zip", "docs/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(raw) != "alpha" || info.Size != 5 {
		t.Fatalf("%q %v", raw, err)
	}
	for inner, want := range map[string]error{"nothing": fs.ErrNotExist, "docs": fs.ErrNotExist, "../outside.txt": fs.ErrNotExist, "secret.txt": ErrLocked} {
		if _, _, err := d.OpenPacked("ann", "box/Stuff.zip", inner); !errors.Is(err, want) {
			t.Fatalf("%s: %v", inner, err)
		}
	}

	// Everything, into a folder named after the ZIP file.
	got, err := d.Extract(ctx, "ann", "box/Stuff.zip", "")
	if err != nil || got.Path != "box/Stuff" || got.Files != 7 || got.Skipped != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	want = []string{"_CON.txt", "docs/", "docs/a.txt", "docs/deep/", "docs/deep/b.txt", "empty/", "etc/", "etc/rooted.txt",
		"top.txt", "what___now_.txt", "win/", "win/style.txt"}
	if have := tree(t, filepath.Join(top, "box", "Stuff")); !slices.Equal(have, want) {
		t.Fatalf("%q", have)
	}
	if info, err := os.Stat(filepath.Join(top, "box", "Stuff", "docs", "a.txt")); err != nil || !info.ModTime().Equal(then) {
		t.Fatal("date lost", err)
	}
	// Nothing escaped anywhere above the user's files.
	for _, p := range tree(t, filepath.Dir(filepath.Dir(top))) {
		if strings.Contains(p, "outside") {
			t.Fatal("escaped: " + p)
		}
	}

	// Again, one file, and a folder: each time under a free name.
	for inner, want := range map[string]string{"": "box/Stuff (2)", "top.txt": "box/top (2).txt", "docs": "box/docs", "docs/deep": "box/deep"} {
		if got, err = d.Extract(ctx, "ann", "box/Stuff.zip", inner); err != nil || got.Path != want {
			t.Fatalf("%q: %+v %v", inner, got, err)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(top, "box", "top.txt")); string(raw) != "mine" {
		t.Fatal("overwritten")
	}
	if have := tree(t, filepath.Join(top, "box", "docs")); !slices.Equal(have, []string{"a.txt", "deep/", "deep/b.txt"}) {
		t.Fatalf("%q", have)
	}
	if got, err = d.Extract(ctx, "ann", "box/Stuff.zip", "empty"); err != nil || got.Path != "box/empty" {
		t.Fatalf("empty folder: %+v %v", got, err)
	}
	if _, err := d.Extract(ctx, "ann", "box/Stuff.zip", "secret.txt"); !errors.Is(err, ErrLocked) {
		t.Fatal(err)
	}
	if _, err := d.Extract(ctx, "ann", "box/Stuff.zip", "nothing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestArchiveGuards(t *testing.T) {
	ctx := context.Background()
	good := archive(t, member{name: "a.txt", content: "fine", method: zip.Store},
		member{name: "b.txt", content: "damaged content", method: zip.Store})
	damaged := bytes.Replace(good, []byte("damaged content"), []byte("DAMAGED content"), 1)
	// A file that claims to be smaller than it is.
	liar := archive(t, member{name: "big.txt", content: strings.Repeat("x", 5000), method: zip.Deflate})
	central := bytes.Index(liar, []byte("PK\x01\x02"))
	binary.LittleEndian.PutUint32(liar[central+24:], 10)
	// A file claiming to be enormous.
	huge := archive(t, member{name: "huge.bin", content: "tiny", method: zip.Store})
	central = bytes.Index(huge, []byte("PK\x01\x02"))
	binary.LittleEndian.PutUint32(huge[central+24:], 3_000_000_000)

	d, top := setUp(t, map[string][]byte{"damaged.zip": damaged, "liar.zip": liar, "huge.zip": huge, "good.zip": good})
	d.space = func() (uint64, uint64) { return 10 << 30, 1 << 30 }

	unchanged := tree(t, top)
	for name, want := range map[string]error{"damaged.zip": ErrDamaged, "liar.zip": ErrDamaged, "huge.zip": ErrNoRoom} {
		if _, err := d.Extract(ctx, "ann", name, ""); !errors.Is(err, want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if _, err := d.Extract(stopped, "ann", "good.zip", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Nothing half done is left behind.
	if have := tree(t, top); !slices.Equal(have, unchanged) {
		t.Fatalf("%q", have)
	}
	if left := tree(t, filepath.Join(filepath.Dir(top), "tmp")); len(left) != 0 {
		t.Fatalf("left in tmp: %q", left)
	}
	r, _, err := d.OpenPacked("ann", "liar.zip", "big.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if raw, err := io.ReadAll(r); !errors.Is(err, ErrDamaged) || len(raw) > 10 {
		t.Fatalf("%d bytes, %v", len(raw), err)
	}
}

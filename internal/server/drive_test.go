package server

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// put uploads a small file.
func (f *fixture) put(c *http.Client, path string, data []byte) {
	f.t.Helper()
	u := f.start(c, path, len(data))
	if len(data) > 0 {
		f.chunk(c, u.ID, 0, string(data), 200)
	}
}

type listing struct {
	Entries []struct {
		ID, Name, Path string
		Dir, Starred   bool
		Size           int64
	}
	Truncated bool
}

func (f *fixture) list(c *http.Client, endpoint string) listing {
	f.t.Helper()
	var out listing
	if err := json.Unmarshal(f.call(c, "GET", endpoint, "", 200), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func paths(l listing) []string {
	out := []string{}
	for _, e := range l.Entries {
		out = append(out, e.Path)
	}
	return out
}

func (f *fixture) expect(c *http.Client, endpoint string, want ...string) {
	f.t.Helper()
	got := paths(f.list(c, endpoint))
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		f.t.Fatalf("%s: %q, want %q", endpoint, got, want)
	}
}

func TestStarsFollowItems(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	f.put(c, "a/b/c.txt", []byte("c"))
	f.put(c, "a-other.txt", []byte("x"))
	f.call(c, "POST", "/api/star", `{"paths":["a/b/c.txt","a/b","a-other.txt"],"starred":true}`, 204)
	f.call(c, "POST", "/api/star", `{"paths":["missing"],"starred":true}`, 404)

	f.call(c, "POST", "/api/move", `{"from":"a","to":"z"}`, 204)
	f.expect(c, "/api/starred", "z/b", "z/b/c.txt", "a-other.txt")
	if !f.list(c, "/api/files?path=z").Entries[0].Starred {
		t.Fatal("the listing does not show the star")
	}

	var trashed struct{ ID string }
	json.Unmarshal(f.call(c, "DELETE", "/api/files?path=z", "", 200), &trashed)
	f.expect(c, "/api/starred", "a-other.txt")
	f.call(c, "POST", "/api/trash/"+trashed.ID, "", 200)
	f.expect(c, "/api/starred", "z/b", "z/b/c.txt", "a-other.txt")

	f.call(c, "POST", "/api/star", `{"paths":["a-other.txt"],"starred":false}`, 204)
	f.expect(c, "/api/starred", "z/b", "z/b/c.txt")
}

func TestTrash(t *testing.T) {
	f := setup(t)
	c, bob := f.client("alice"), f.client("bob")
	f.put(c, "docs/a.txt", []byte("first"))
	var one, two struct{ ID string }
	json.Unmarshal(f.call(c, "DELETE", "/api/files?path=docs/a.txt", "", 200), &one)
	f.put(c, "docs/a.txt", []byte("second"))
	json.Unmarshal(f.call(c, "DELETE", "/api/files?path=docs", "", 200), &two)

	got := f.list(c, "/api/trash")
	if len(got.Entries) != 2 || got.Entries[0].Path != "docs" || !got.Entries[0].Dir || got.Entries[0].Size != 6 {
		t.Fatalf("trash: %+v", got.Entries)
	}
	f.expect(c, "/api/files")

	// Another user can neither see, restore nor purge it.
	f.expect(bob, "/api/trash")
	f.call(bob, "POST", "/api/trash/"+one.ID, "", 404)
	f.call(bob, "DELETE", "/api/trash/"+one.ID, "", 404)
	f.call(c, "POST", "/api/trash/not-an-id", "", 400)
	f.call(c, "DELETE", "/api/trash/..", "", 405) // refused by the router

	// Restoring recreates the folder and never overwrites.
	f.call(c, "POST", "/api/trash/"+one.ID, "", 200)
	f.call(c, "POST", "/api/trash/"+two.ID, "", 200)
	f.expect(c, "/api/files", "docs", "docs (2)")
	if string(f.call(c, "GET", "/api/download?path=docs/a.txt", "", 200)) != "first" {
		t.Fatal("wrong file restored")
	}

	f.call(c, "DELETE", "/api/files?path=docs", "", 200)
	f.call(c, "DELETE", "/api/files?path=docs+(2)", "", 200)
	if err := f.drive.CleanTrash(time.Hour); err != nil {
		t.Fatal(err)
	}
	first := f.list(c, "/api/trash").Entries
	if len(first) != 2 {
		t.Fatal("fresh trash was cleaned away")
	}
	f.call(c, "DELETE", "/api/trash/"+first[0].ID, "", 204)
	f.call(c, "DELETE", "/api/trash", "", 204)
	f.expect(c, "/api/trash")

	f.put(c, "old", []byte("1"))
	f.call(c, "DELETE", "/api/files?path=old", "", 200)
	if err := f.drive.CleanTrash(0); err != nil {
		t.Fatal(err)
	}
	f.expect(c, "/api/trash")
}

func TestSearchRecentUsage(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	f.put(c, "Holiday/beach.jpg", []byte("12345"))
	f.put(c, "Holiday/notes.txt", []byte("12"))
	f.put(c, "work.txt", []byte("1"))
	f.expect(c, "/api/search?q=HOL", "Holiday")
	f.expect(c, "/api/search?q=.txt", "Holiday/notes.txt", "work.txt")
	f.expect(c, "/api/search?q=%20")
	f.expect(c, "/api/search?q=users.json")
	f.expect(f.client("bob"), "/api/search?q=txt")
	f.expect(c, "/api/recent", "Holiday/beach.jpg", "Holiday/notes.txt", "work.txt")

	var u struct{ Used, Trash int64 }
	f.call(c, "DELETE", "/api/files?path=work.txt", "", 200)
	json.Unmarshal(f.call(c, "GET", "/api/usage", "", 200), &u)
	if u.Used != 7 || u.Trash < 1 {
		t.Fatalf("usage %+v", u)
	}
}

func TestCopy(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	f.put(c, "a/b/c.txt", []byte("data"))
	f.call(c, "POST", "/api/copy", `{"from":"a","to":"a/inside"}`, 400)
	f.call(c, "POST", "/api/copy", `{"from":"a","to":"../x"}`, 400)
	f.call(c, "POST", "/api/copy", `{"from":"none","to":"x"}`, 404)
	got := f.call(c, "POST", "/api/copy", `{"from":"a","to":"a"}`, 200)
	if !strings.Contains(string(got), `"a (2)"`) {
		t.Fatalf("copy named %s", got)
	}
	f.call(c, "POST", "/api/copy", `{"from":"a/b/c.txt","to":"a/b/Copy of c.txt"}`, 200)
	for _, p := range []string{"a (2)/b/c.txt", "a/b/Copy of c.txt", "a/b/c.txt"} {
		if string(f.call(c, "GET", "/api/download"+q(p), "", 200)) != "data" {
			t.Fatal("wrong content in ", p)
		}
	}
}

func TestZip(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	f.put(c, "dir/one.txt", []byte("one"))
	f.put(c, "dir/sub/two.txt", []byte("two"))
	f.put(c, "one.txt", []byte("other"))
	f.call(c, "POST", "/api/folders", `{"path":"dir/empty"}`, 204)

	post := func(who *http.Client, origin string, want int, items ...string) []byte {
		t.Helper()
		req, _ := http.NewRequest("POST", f.url+"/api/zip", strings.NewReader(url.Values{"path": items}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		res, err := who.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("zip %v: %d %s", items, res.StatusCode, body)
		}
		return body
	}
	body := post(c, f.url, 200, "dir", "one.txt", "dir/one.txt")
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, file := range z.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r)
		r.Close()
		got[file.Name] = string(data)
	}
	want := map[string]string{
		"dir/": "", "dir/empty/": "", "dir/sub/": "", "dir/one.txt": "one",
		"dir/sub/two.txt": "two", "one.txt": "other", "one (2).txt": "one",
	}
	if len(got) != len(want) {
		t.Fatalf("zip holds %v", got)
	}
	for name, data := range want {
		if got[name] != data {
			t.Errorf("%s holds %q", name, got[name])
		}
	}
	post(c, "", 400)
	post(c, "", 400, "../users.json")
	post(f.client("bob"), "", 404, "one.txt")
	post(c, "http://evil.example", 403, "one.txt")
}

func TestViewIsSafe(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	f.put(c, "page.html", []byte("<script>alert(1)</script>"))
	f.put(c, "icon.svg", []byte("<svg/>"))
	f.put(c, "paper.PDF", []byte("%PDF-1.4"))
	f.put(c, "program.exe", []byte("MZ"))
	for name, want := range map[string][2]string{
		"page.html": {"text/plain; charset=utf-8", "sandbox"},
		"icon.svg":  {"image/svg+xml", "sandbox; default-src 'none'"},
		"paper.PDF": {"application/pdf", "frame-ancestors 'self'"},
	} {
		res, err := c.Get(f.url + "/api/view" + q(name))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.Header.Get("Content-Type") != want[0] || !strings.Contains(res.Header.Get("Content-Security-Policy"), want[1]) {
			t.Errorf("%s: %v", name, res.Header)
		}
	}
	f.call(c, "GET", "/api/view?path=program.exe", "", 415)
	f.call(f.client(""), "GET", "/api/view?path=page.html", "", 401)
}

// turned returns a JPEG carrying an EXIF orientation.
func turned(t *testing.T, img image.Image, orientation int) []byte {
	var plain bytes.Buffer
	if err := jpeg.Encode(&plain, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	tiff := []byte{'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 1, 0x12, 0, 3, 0, 0, 0, 1, 0, byte(orientation), 0, 0, 0, 0, 0, 0}
	segment := append([]byte("Exif\x00\x00"), tiff...)
	out := []byte{0xff, 0xd8, 0xff, 0xe1}
	out = binary.BigEndian.AppendUint16(out, uint16(len(segment)+2))
	return append(append(out, segment...), plain.Bytes()[2:]...)
}

func TestThumbnails(t *testing.T) {
	f := setup(t)
	c := f.client("alice")
	// Left half red, right half blue.
	img := image.NewRGBA(image.Rect(0, 0, 1600, 800))
	for y := range 800 {
		for x := range 1600 {
			px := color.RGBA{255, 0, 0, 255}
			if x >= 800 {
				px = color.RGBA{0, 0, 255, 255}
			}
			img.SetRGBA(x, y, px)
		}
	}
	var asPNG bytes.Buffer
	png.Encode(&asPNG, img)
	f.put(c, "wide.png", asPNG.Bytes())
	f.put(c, "phone.jpg", turned(t, img, 6)) // held sideways
	f.put(c, "broken.jpg", []byte("not a picture"))

	get := func(name string) image.Image {
		t.Helper()
		got, err := jpeg.Decode(bytes.NewReader(f.call(c, "GET", "/api/thumb?path="+name, "", 200)))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	red := func(i image.Image, x, y int) bool {
		r, _, b, _ := i.At(x, y).RGBA()
		return r > 0xc000 && b < 0x4000
	}
	wide := get("wide.png")
	if wide.Bounds().Dx() != 400 || wide.Bounds().Dy() != 200 || !red(wide, 50, 100) || red(wide, 350, 100) {
		t.Fatalf("wide thumbnail %v", wide.Bounds())
	}
	// Turned a quarter clockwise, the left half is now on top.
	phone := get("phone.jpg")
	if phone.Bounds().Dx() != 200 || phone.Bounds().Dy() != 400 || !red(phone, 100, 50) || red(phone, 100, 350) {
		t.Fatalf("turned thumbnail %v", phone.Bounds())
	}
	get("wide.png") // from the cache
	f.call(c, "GET", "/api/thumb?path=broken.jpg", "", 415)
	f.call(f.client("bob"), "GET", "/api/thumb?path=wide.png", "", 404)
}

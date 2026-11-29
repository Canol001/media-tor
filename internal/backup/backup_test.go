package backup_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"mediator/internal/auth"
	"mediator/internal/backup"
	"mediator/internal/drive"
	"mediator/internal/phones"
	"mediator/internal/server"
)

type world struct {
	t       *testing.T
	drive   *drive.Drive
	paired  *phones.Store
	address string
	invite  backup.Invite
}

func newWorld(t *testing.T) *world {
	dir := t.TempDir()
	accounts := auth.New(dir)
	if err := accounts.SetPassword("ann", "long-password", true); err != nil {
		t.Fatal(err)
	}
	files, err := drive.New(filepath.Join(dir, "accounts"))
	if err != nil {
		t.Fatal(err)
	}
	paired, err := phones.Open(filepath.Join(dir, "phones.json"))
	if err != nil {
		t.Fatal(err)
	}
	var handler http.Handler
	web := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(web.Close)
	sum := sha256.Sum256(web.Certificate().Raw)
	fingerprint := hex.EncodeToString(sum[:])
	handler = server.New(accounts, files, fstest.MapFS{}, server.WithPhones(paired, fingerprint, 8444, "",
		func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("192.168.77.7/24")} }))
	code, _ := paired.NewCode("ann")
	return &world{t: t, drive: files, paired: paired, address: web.URL,
		invite: backup.Invite{Code: code, Fingerprint: fingerprint, Addresses: []string{web.URL}}}
}

func (w *world) read(path string) string {
	w.t.Helper()
	f, _, err := w.drive.Open("ann", path)
	if err != nil {
		w.t.Fatalf("%s: %v", path, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(raw)
}

func write(t *testing.T, path, content string, modified time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func TestBackup(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()

	wrong := w.invite
	wrong.Code = "AAAA-AAAA-AAAA"
	var refused *backup.Refused
	if _, err := backup.Pair(ctx, wrong, "PC", backup.Identity{}); !errors.As(err, &refused) || !strings.Contains(err.Error(), "wrong or has expired") {
		t.Fatalf("wrong code: %v", err)
	}
	other := w.invite
	other.Fingerprint = strings.Repeat("0", 64)
	if _, err := backup.Pair(ctx, other, "PC", backup.Identity{}); err == nil || !strings.Contains(err.Error(), "not the server") {
		t.Fatalf("another certificate: %v", err)
	}
	// The first address leads nowhere.
	moved := w.invite
	moved.Addresses = []string{"127.0.0.1:1", w.address}
	pairing, err := backup.Pair(ctx, moved, "Study PC", backup.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	if pairing.Name != "Study PC" || pairing.User != "ann" || pairing.Token == "" || pairing.Address != w.address ||
		!strings.Contains(strings.Join(pairing.Addresses, " "), "https://192.168.77.7:8444") {
		t.Fatalf("%+v", pairing)
	}
	if list := w.paired.List("ann"); len(list) != 1 || list[0].Kind != phones.Computer {
		t.Fatalf("%+v", list)
	}

	documents := filepath.Join(t.TempDir(), "Documents")
	then := time.Date(2024, 3, 5, 10, 0, 0, 0, time.UTC)
	big := make([]byte, 19<<20)
	random := rand.NewChaCha8([32]byte{1})
	random.Read(big)
	write(t, filepath.Join(documents, "report.txt"), "first draft", then)
	write(t, filepath.Join(documents, "sub folder", "ünïcode.bin"), string(big), then)
	write(t, filepath.Join(documents, "empty.txt"), "", then)
	for _, junk := range []string{"~$report.docx", "x.tmp", "desktop.ini", "movie.crdownload",
		filepath.Join("node_modules", "a.js"), filepath.Join("sub folder", "Thumbs.db")} {
		write(t, filepath.Join(documents, junk), "junk", then)
	}
	folders := []backup.Folder{{Path: documents, Label: "Documents"}, {Path: filepath.Join(documents, "gone"), Label: "Gone"}}
	journalPath := filepath.Join(t.TempDir(), "done.log")
	journal, err := backup.OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, report func(backup.Progress)) (backup.Result, error) {
		if report == nil {
			report = func(backup.Progress) {}
		}
		return backup.Run(ctx, pairing, folders, journal, report)
	}

	// Stopped part way through the big file, then continued.
	stopping, stop := context.WithCancel(ctx)
	_, err = run(stopping, func(p backup.Progress) {
		if p.Bytes >= 8<<20 {
			stop()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stopping: %v", err)
	}
	resumed := int64(-1)
	result, err := run(ctx, func(p backup.Progress) {
		if p.Size == int64(len(big)) && p.Bytes > 0 && resumed < 0 {
			resumed = p.Bytes
		}
	})
	if err != nil || result.Failed != 0 || len(result.Problems) != 1 || !strings.Contains(result.Problems[0], "gone") {
		t.Fatalf("%+v %v", result, err)
	}
	if resumed < 16<<20 {
		t.Fatalf("did not resume: first progress at %d", resumed)
	}
	base := "Computer backup/Study PC/Documents/"
	if w.read(base+"report.txt") != "first draft" || w.read(base+"empty.txt") != "" || !bytes.Equal([]byte(w.read(base+"sub folder/ünïcode.bin")), big) {
		t.Fatal("contents differ")
	}
	entries, err := w.drive.List("ann", strings.TrimSuffix(base, "/"))
	if err != nil || len(entries) != 3 {
		t.Fatalf("junk was sent: %+v %v", entries, err)
	}
	for _, e := range entries {
		if !e.Dir && !e.Modified.Equal(then) {
			t.Fatalf("date of %s is %v", e.Name, e.Modified)
		}
	}

	// Nothing new: the server is not even needed.
	if result, err = run(ctx, nil); err != nil || result.Total != 0 || result.Sent != 0 {
		t.Fatalf("again: %+v %v", result, err)
	}

	// Changed without changing size: sent again, and the old one is in the trash.
	write(t, filepath.Join(documents, "report.txt"), "final draft", then.Add(time.Hour))
	if result, err = run(ctx, nil); err != nil || result.Sent != 1 {
		t.Fatalf("changed: %+v %v", result, err)
	}
	if w.read(base+"report.txt") != "final draft" {
		t.Fatal("the new version did not take the name")
	}
	trash, err := w.drive.TrashList("ann")
	if err != nil || len(trash) != 1 || trash[0].Path != base+"report.txt" {
		t.Fatalf("trash: %+v %v", trash, err)
	}
	if entries, _ = w.drive.List("ann", strings.TrimSuffix(base, "/")); len(entries) != 3 {
		t.Fatalf("copies piled up: %+v", entries)
	}

	// A forgotten journal sends nothing twice.
	if err := journal.Reset(); err != nil {
		t.Fatal(err)
	}
	if result, err = run(ctx, nil); err != nil || result.Total != 3 || result.Sent != 0 {
		t.Fatalf("after forgetting: %+v %v", result, err)
	}
	// What was recorded is read back.
	reopened, err := backup.OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	journal = reopened
	if result, err = run(ctx, nil); err != nil || result.Total != 0 {
		t.Fatalf("journal: %+v %v", result, err)
	}

	// Many long names are asked about in several questions.
	for i := range 450 {
		write(t, filepath.Join(documents, "many", fmt.Sprintf("%s %03d.txt", strings.Repeat("long & name ", 15), i)), "x", then)
	}
	if result, err = run(ctx, nil); err != nil || result.Sent != 450 || result.Failed != 0 {
		t.Fatalf("many: %+v %v", result, err)
	}

	// Deleting on the computer deletes nothing on the server.
	if err := os.Remove(filepath.Join(documents, "empty.txt")); err != nil {
		t.Fatal(err)
	}
	if result, err = run(ctx, nil); err != nil || result.Total != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	w.read(base + "empty.txt")

	// Removed on the web page: refused.
	if _, err := w.paired.Remove("ann", w.paired.List("ann")[0].ID); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(documents, "late.txt"), "late", then)
	if _, err = run(ctx, nil); !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
		t.Fatalf("removed: %v", err)
	}
}

func TestDownload(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	pairing, err := backup.Pair(ctx, w.invite, "PC", backup.Identity{})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "Stuff")
	then := time.Date(2022, 2, 3, 4, 5, 6, 0, time.UTC)
	big := make([]byte, 6<<20)
	random := rand.NewChaCha8([32]byte{2})
	random.Read(big)
	write(t, filepath.Join(source, "big.bin"), string(big), then)
	write(t, filepath.Join(source, "sub", "small.txt"), "small", then)
	write(t, filepath.Join(source, "empty"), "", then)
	journal, err := backup.OpenJournal(filepath.Join(t.TempDir(), "done"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Run(ctx, pairing, []backup.Folder{{Path: source, Label: "Stuff"}}, journal, func(backup.Progress) {}); err != nil {
		t.Fatal(err)
	}
	client, err := backup.Connect(ctx, pairing.Addresses[:1], pairing.Fingerprint, pairing.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	top, err := client.List(ctx, "")
	if err != nil || top.All || top.Name != "PC" || len(top.Entries) != 1 || !top.Entries[0].Dir {
		t.Fatalf("%+v %v", top, err)
	}
	found, err := client.Search(ctx, "small")
	if err != nil || len(found.Entries) != 1 || found.Entries[0].Path != "Stuff/sub/small.txt" {
		t.Fatalf("%+v %v", found, err)
	}
	all, err := client.Files(ctx, "Stuff")
	if err != nil || len(all.Entries) != 3 {
		t.Fatalf("%+v %v", all, err)
	}
	into := t.TempDir()
	wanted := map[string]backup.Wanted{}
	for _, e := range all.Entries {
		wanted[e.Name] = backup.Wanted{Entry: e, To: e.Path}
	}
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	// Stopped part way, then continued from there.
	stopping, stop := context.WithCancel(ctx)
	if _, _, err := client.Download(stopping, wanted["big.bin"], into, func(n int64) {
		if n > 2<<20 {
			stop()
		}
	}); err == nil {
		t.Fatal("was not stopped")
	}
	parts, _ := filepath.Glob(filepath.Join(into, "Stuff", "*.part"))
	if len(parts) != 1 {
		t.Fatalf("%q", parts)
	}
	kept, err := os.Stat(parts[0])
	if err != nil || kept.Size() < 2<<20 {
		t.Fatal("nothing kept", err)
	}
	first := int64(-1)
	saved, already, err := client.Download(ctx, wanted["big.bin"], into, func(n int64) {
		if first < 0 {
			first = n
		}
	})
	if err != nil || already || read(saved) != string(big) || first <= kept.Size() {
		t.Fatalf("resume: %v %v from %d, had %d", err, already, first, kept.Size())
	}
	if info, _ := os.Stat(saved); !info.ModTime().Equal(then) {
		t.Fatal("date lost")
	}
	if parts, _ = filepath.Glob(filepath.Join(into, "Stuff", "*.part")); len(parts) != 0 {
		t.Fatalf("left over: %q", parts)
	}
	// The same file again is recognised; another of that name goes beside it.
	if _, already, err = client.Download(ctx, wanted["big.bin"], into, nil); err != nil || !already {
		t.Fatal("fetched twice", err)
	}
	mine := filepath.Join(into, "Stuff", "sub", "small.txt")
	write(t, mine, "my own work", time.Now())
	saved, already, err = client.Download(ctx, wanted["small.txt"], into, nil)
	if err != nil || already || saved != filepath.Join(into, "Stuff", "sub", "small (2).txt") || read(saved) != "small" || read(mine) != "my own work" {
		t.Fatalf("%q %v %v", saved, already, err)
	}
	if again, already, err := client.Download(ctx, wanted["small.txt"], into, nil); err != nil || !already || again != saved {
		t.Fatalf("%q %v %v", again, already, err)
	}
	if saved, _, err = client.Download(ctx, wanted["empty"], into, nil); err != nil || read(saved) != "" {
		t.Fatal(err)
	}
	// A server naming places elsewhere gets nowhere.
	for _, to := range []string{"../../escape.txt", `..\..\escape.txt`, "/escape.txt", "C:/escape.txt", "a/../../escape.txt", ""} {
		path, err := backup.Place(into, to)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(into, path); err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Fatalf("%q goes to %q", to, path)
		}
	}
	gone := wanted["small.txt"]
	gone.Path, gone.To = "Stuff/missing", "missing"
	var refused *backup.Refused
	if _, _, err := client.Download(ctx, gone, into, nil); !errors.As(err, &refused) || refused.Status != 404 {
		t.Fatal(err)
	}
}

func TestLinks(t *testing.T) {
	f := strings.Repeat("ab", 32)
	link := "https://192.168.1.5:8444/pair.html#" + url.Values{"c": {"ABCD-EFGH-JKLM"}, "f": {f},
		"a": {"192.168.1.5:8444", "mediator.local:8444"}}.Encode()
	in, err := backup.ParseLink("  " + link + "\r\n")
	if err != nil || in.Code != "ABCD-EFGH-JKLM" || in.Fingerprint != f ||
		strings.Join(in.Addresses, " ") != "https://192.168.1.5:8444 https://mediator.local:8444" {
		t.Fatalf("%+v %v", in, err)
	}
	for _, bad := range []string{"", "nonsense", "https://x/pair.html#c=ABCD-EFGH-JKLM", strings.Replace(link, f, "zz", 1),
		"https://x/#c=ABCD-EFGH-JKLM&f=" + f + "&a=evil%40host"} {
		if _, err := backup.ParseLink(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	for given, want := range map[string]string{"192.168.1.2": "https://192.168.1.2:8444", " https://host:9000/x ": "https://host:9000", "HTTP://mediator.local": "https://mediator.local:8444"} {
		if got, err := backup.BaseOf(given); err != nil || got != want {
			t.Fatalf("%q: %q %v", given, got, err)
		}
	}
}

func TestCleanName(t *testing.T) {
	for given, want := range map[string]string{"report.txt": "report.txt", "a:b?.txt": "a_b_.txt", "dots.": "dots_", "NUL.txt": "_NUL.txt", "..": "._", "": "_"} {
		if got := backup.CleanName(given); got != want {
			t.Errorf("%q: %q, want %q", given, got, want)
		}
	}
	long := backup.CleanName(strings.Repeat("é", 300) + ".docx")
	if len(long) > 240 || !strings.HasSuffix(long, ".docx") {
		t.Errorf("%d %q", len(long), long)
	}
}

package drive

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// Stars are kept as a list of paths. Renaming, moving and trashing an item
// carry its star along, and those of everything inside it.

const starsFile = "stars.json"

func readStars(root *os.Root) (map[string]bool, error) {
	stars := map[string]bool{}
	raw, err := root.ReadFile(starsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return stars, nil
	}
	if err != nil {
		return nil, err
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("read stars: %w", err)
	}
	for _, p := range list {
		stars[p] = true
	}
	return stars, nil
}

// writeStars replaces the list. The caller holds d.mu.
func writeStars(root *os.Root, stars map[string]bool) error {
	list := make([]string, 0, len(stars))
	for p := range stars {
		list = append(list, p)
	}
	slices.Sort(list)
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if err := root.WriteFile(starsFile+".tmp", raw, 0o600); err != nil {
		return err
	}
	return root.Rename(starsFile+".tmp", starsFile)
}

// within returns what follows parent in p, if p is parent or inside it.
func within(p, parent string) (rest string, ok bool) {
	if p == parent {
		return "", true
	}
	if rest, ok := strings.CutPrefix(p, parent+"/"); ok {
		return "/" + rest, true
	}
	return "", false
}

// takeStars removes the stars at and inside p, returning where they were
// relative to p. The caller holds d.mu.
func takeStars(root *os.Root, p string) ([]string, error) {
	stars, err := readStars(root)
	if err != nil {
		return nil, err
	}
	var taken []string
	for s := range stars {
		if rest, ok := within(s, p); ok {
			taken = append(taken, rest)
			delete(stars, s)
		}
	}
	if taken == nil {
		return nil, nil
	}
	return taken, writeStars(root, stars)
}

// putStars stars the places relative to p. The caller holds d.mu.
func putStars(root *os.Root, p string, relative []string) error {
	if len(relative) == 0 {
		return nil
	}
	stars, err := readStars(root)
	if err != nil {
		return err
	}
	for _, rest := range relative {
		stars[p+rest] = true
	}
	return writeStars(root, stars)
}

// moveStars follows a rename. The caller holds d.mu.
func moveStars(root *os.Root, from, to string) error {
	taken, err := takeStars(root, from)
	if err != nil {
		return err
	}
	return putStars(root, to, taken)
}

// SetStarred adds or removes the star on each path.
func (d *Drive) SetStarred(user string, paths []string, on bool) error {
	root, err := d.open(user)
	if err != nil {
		return err
	}
	defer root.Close()

	d.mu.Lock()
	defer d.mu.Unlock()
	stars, err := readStars(root)
	if err != nil {
		return err
	}
	for _, p := range paths {
		p, err := target(p)
		if err != nil {
			return err
		}
		if !on {
			delete(stars, p)
			continue
		}
		if _, err := root.Stat(inFiles(p)); err != nil {
			return err
		}
		stars[p] = true
	}
	return writeStars(root, stars)
}

// Starred lists the starred items.
func (d *Drive) Starred(user string) ([]Entry, error) {
	root, err := d.open(user)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	stars, err := readStars(root)
	if err != nil {
		return nil, err
	}
	entries := []Entry{}
	for p := range stars {
		// Items removed outside the program are simply not shown.
		if _, err := Clean(p); err != nil {
			continue
		}
		info, err := root.Stat(inFiles(p))
		if err != nil || !(info.IsDir() || info.Mode().IsRegular()) {
			continue
		}
		entries = append(entries, entry(p, info, stars))
	}
	slices.SortFunc(entries, byName)
	return entries, nil
}

package backup

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Folder is one folder of this computer to back up, and its name on the server.
type Folder struct {
	Path  string `json:"path"`
	Label string `json:"label"`
	// Skip lists folders inside it to leave alone, such as where downloads go:
	// what came from the server is not sent back.
	Skip []string `json:"-"`
}

// Skipped says what a scan left out on purpose, or could not read.
type Skipped struct {
	OnlineOnly int      // kept in a cloud service and not on this computer
	Unreadable []string // folders or files that could not be looked at
}

const maxProblems = 5

// Folders that only hold what programs make again, or the system's own things.
var skippedFolders = map[string]bool{
	"node_modules": true, "$recycle.bin": true, "system volume information": true,
}

func skippedFile(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "desktop.ini", "thumbs.db", ".ds_store":
		return true
	}
	// Office's lock files, and files still being written.
	if strings.HasPrefix(name, "~$") {
		return true
	}
	switch filepath.Ext(name) {
	case ".tmp", ".crdownload", ".part", ".partial":
		return true
	}
	return false
}

// Scan visits every file to be backed up in the folders. A folder or file that
// cannot be read is noted and passed over. Links to other places are not
// followed.
func Scan(ctx context.Context, folders []Folder, visit func(Item)) (Skipped, error) {
	var skipped Skipped
	note := func(path string) {
		if len(skipped.Unreadable) < maxProblems {
			skipped.Unreadable = append(skipped.Unreadable, path)
		}
	}
	for _, folder := range folders {
		root := folder.Path
		// The chosen folder itself may be a link to the real one.
		if info, err := os.Lstat(root); err == nil && !info.IsDir() {
			if real, err := filepath.EvalSymlinks(root); err == nil {
				root = real
			}
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			note(folder.Path) // for example a drive that is not plugged in
			continue
		}
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				note(path)
				return nil
			}
			if path == root {
				return nil
			}
			if entry.IsDir() {
				inside, err := filepath.Rel(root, path)
				if err == nil && slices.ContainsFunc(folder.Skip, func(skip string) bool {
					return strings.EqualFold(filepath.Join(folder.Path, inside), filepath.Clean(skip))
				}) {
					return fs.SkipDir
				}
				if skippedFolders[strings.ToLower(entry.Name())] {
					return fs.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() || skippedFile(entry.Name()) {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				note(path)
				return nil
			}
			switch kindOf(info) {
			case hiddenSystem:
				return nil
			case onlineOnly:
				// Reading it would download it.
				skipped.OnlineOnly++
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				note(path)
				return nil
			}
			parts := []string{folder.Label}
			for _, part := range strings.Split(filepath.ToSlash(relative), "/") {
				parts = append(parts, CleanName(part))
			}
			visit(Item{Path: strings.Join(parts, "/"), Size: info.Size(), Modified: info.ModTime().UnixMilli(), Local: path})
			return nil
		})
		if err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

type fileKind int

const (
	ordinary fileKind = iota
	hiddenSystem
	onlineOnly
)

const maxNameBytes = 240 // leaves room for " (2)" under the server's limit

// CleanName turns a name into one the server accepts.
func CleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`\/:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(name, "_"))
	if len(name) > maxNameBytes {
		// Shortened before the type, which is kept.
		extension := filepath.Ext(name)
		if len(extension) > 20 {
			extension = ""
		}
		stem := name[:maxNameBytes-len(extension)]
		for !utf8.ValidString(stem) {
			stem = stem[:len(stem)-1]
		}
		name = stem + extension
	}
	if name == "" {
		return "_"
	}
	if last := name[len(name)-1]; last == '.' || last == ' ' {
		name = name[:len(name)-1] + "_"
	}
	stem, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch strings.TrimRight(stem, " ") {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		name = "_" + name
	}
	return name
}

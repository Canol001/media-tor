//go:build !windows

package backup

import "io/fs"

func kindOf(fs.FileInfo) fileKind { return ordinary }

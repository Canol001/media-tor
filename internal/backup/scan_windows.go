package backup

import (
	"io/fs"
	"syscall"
)

const (
	attributeHidden       = 0x2
	attributeSystem       = 0x4
	attributeOffline      = 0x1000
	attributeRecallOnOpen = 0x40000
	attributeRecallOnData = 0x400000
)

func kindOf(info fs.FileInfo) fileKind {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return ordinary
	}
	switch a := data.FileAttributes; {
	case a&attributeHidden != 0 && a&attributeSystem != 0:
		return hiddenSystem
	case a&(attributeOffline|attributeRecallOnOpen|attributeRecallOnData) != 0:
		return onlineOnly
	}
	return ordinary
}

//go:build windows

package fsutil

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/windows"
)

// ListDrives enumerates mounted Windows logical drives with volume labels and space info.
func ListDrives() []DriveInfo {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}

	var drives []DriveInfo
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := fmt.Sprintf("%c:\\", 'A'+i)
		info := DriveInfo{Root: root}

		rootPtr, err := windows.UTF16PtrFromString(root)
		if err != nil {
			drives = append(drives, info)
			continue
		}

		// Get volume label (safe fallback if drive is empty/unready).
		var labelBuf [windows.MAX_PATH + 1]uint16
		if err := windows.GetVolumeInformation(
			rootPtr,
			&labelBuf[0],
			uint32(len(labelBuf)),
			nil,
			nil,
			nil,
			nil,
			0,
		); err == nil {
			info.Label = syscall.UTF16ToString(labelBuf[:])
		}

		// Get disk space (safe fallback if drive is empty/unready).
		var freeBytes, totalBytes, totalFree uint64
		if err := windows.GetDiskFreeSpaceEx(
			rootPtr,
			&freeBytes,
			&totalBytes,
			&totalFree,
		); err == nil {
			info.FreeBytes = freeBytes
			info.TotalBytes = totalBytes
		}

		drives = append(drives, info)
	}
	return drives
}

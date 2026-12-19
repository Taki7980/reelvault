//go:build !windows

package fsutil

import "os"

// ListDrives returns the root filesystem and the user's home directory if distinct.
func ListDrives() []DriveInfo {
	drives := []DriveInfo{
		{Root: "/", Label: "Root"},
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		drives = append(drives, DriveInfo{Root: home, Label: "Home"})
	}
	return drives
}

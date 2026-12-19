package fsutil

// DriveInfo describes a logical drive or root filesystem entry.
type DriveInfo struct {
	Root       string
	Label      string
	FreeBytes  uint64
	TotalBytes uint64
}

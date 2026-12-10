//go:build !windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

// Setup is called once at start-up.
func Setup() {}

var fsNames = map[int64]string{
	0xEF53:     "ext4",
	0x01021994: "tmpfs",
	0x58465342: "xfs",
	0x9123683E: "btrfs",
	0x794c7630: "overlay",
	0x4d44:     "vfat",
	0x2011BAB0: "exfat",
	0x7366746e: "ntfs3",
	0x5346544e: "ntfs",
	0x65735546: "fuse",
	0x6969:     "nfs",
}

// VolumeOf describes the volume holding path.
func VolumeOf(path string) (Volume, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(existing(path), &st); err != nil {
		return Volume{}, err
	}
	v := Volume{Root: "/", Cluster: int64(st.Bsize)}
	v.Free = int64(st.Bavail) * int64(st.Bsize)
	v.Total = int64(st.Blocks) * int64(st.Bsize)
	if runtime.GOOS == "linux" {
		t := int64(st.Type) & 0xFFFFFFFF
		v.FS = fsNames[t]
		if v.FS == "" {
			v.FS = "unknown"
		}
		switch v.FS {
		case "ext4", "tmpfs", "xfs", "btrfs", "overlay", "ntfs3":
			v.Sparse = true
		}
	}
	if os.Getenv("GOBBLE_FORCE_NO_SPARSE") == "1" {
		v.Sparse = false
	}
	if FreeOverride != nil {
		if free, total, ok := FreeOverride(path); ok {
			v.Free, v.Total = free, total
		}
	}
	return v, nil
}

// FreeBytes returns the space available to this user on path's volume.
func FreeBytes(path string) (int64, error) {
	if FreeOverride != nil {
		if free, _, ok := FreeOverride(path); ok {
			return free, nil
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(existing(path), &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// SameVolume reports whether a and b are on the same volume.
func SameVolume(a, b string) (bool, error) {
	sa, err := os.Stat(existing(a))
	if err != nil {
		return false, err
	}
	sb, err := os.Stat(existing(b))
	if err != nil {
		return false, err
	}
	return sa.Sys().(*syscall.Stat_t).Dev == sb.Sys().(*syscall.Stat_t).Dev, nil
}

// Allocated returns how many bytes of disk a file really occupies.
func Allocated(path string) (int64, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return int64(st.Sys().(*syscall.Stat_t).Blocks) * 512, nil
}

// MakeSparse is a no-op on Unix: every file can have holes.
func MakeSparse(f *os.File) error { return nil }

// Shrink cuts an open file to size; the space is released immediately.
func Shrink(f *os.File, size int64) error { return f.Truncate(size) }

// IsSharingViolation reports whether err means another program has the file open.
func IsSharingViolation(err error) bool { return errors.Is(err, syscall.ETXTBSY) }

// Reveal opens a file manager at path.
func Reveal(path string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", "-R", path).Start()
	}
	return exec.Command("xdg-open", path).Start()
}

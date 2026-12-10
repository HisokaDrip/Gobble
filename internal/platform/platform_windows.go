//go:build windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	fsctlSetSparse     = 0x000900C4
	fsctlSetZeroData   = 0x000980C8
	fileSupportsSparse = 0x00000040
)

var (
	kernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	procGetCompressedFileSizeW = kernel32.NewProc("GetCompressedFileSizeW")
	procSetErrorMode           = kernel32.NewProc("SetErrorMode")
	procGetDiskFreeSpaceW      = kernel32.NewProc("GetDiskFreeSpaceW")
)

// Setup is called once at start-up.
func Setup() {
	const semFailCriticalErrors, semNoOpenFileErrorBox = 0x0001, 0x8000
	procSetErrorMode.Call(semFailCriticalErrors | semNoOpenFileErrorBox)
}

func volumeRoot(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(existing(path))
	if err != nil {
		return "", err
	}
	buf := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(p, &buf[0], uint32(len(buf))); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf), nil
}

// VolumeOf describes the volume holding path.
func VolumeOf(path string) (Volume, error) {
	root, err := volumeRoot(path)
	if err != nil {
		return Volume{}, err
	}
	rp, _ := windows.UTF16PtrFromString(root)
	var label, fsName [windows.MAX_PATH + 1]uint16
	var serial, maxLen, flags uint32
	if err := windows.GetVolumeInformation(rp, &label[0], uint32(len(label)), &serial, &maxLen, &flags, &fsName[0], uint32(len(fsName))); err != nil {
		return Volume{}, err
	}
	v := Volume{Root: root, Label: windows.UTF16ToString(label[:]), FS: windows.UTF16ToString(fsName[:]), Sparse: flags&fileSupportsSparse != 0}
	if os.Getenv("GOBBLE_FORCE_NO_SPARSE") == "1" { // tests: behave like FAT32/exFAT
		v.Sparse = false
	}
	var spc, bps, freeClusters, totalClusters uint32
	if r, _, _ := procGetDiskFreeSpaceW.Call(uintptr(unsafe.Pointer(rp)), uintptr(unsafe.Pointer(&spc)),
		uintptr(unsafe.Pointer(&bps)), uintptr(unsafe.Pointer(&freeClusters)), uintptr(unsafe.Pointer(&totalClusters))); r != 0 {
		v.Cluster = int64(spc) * int64(bps)
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(rp, &free, &total, &totalFree); err == nil {
		v.Free, v.Total = int64(free), int64(total)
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
	p, err := windows.UTF16PtrFromString(existing(path))
	if err != nil {
		return 0, err
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return 0, err
	}
	return int64(free), nil
}

// SameVolume reports whether a and b are on the same volume.
func SameVolume(a, b string) (bool, error) {
	ra, err := volumeRoot(a)
	if err != nil {
		return false, err
	}
	rb, err := volumeRoot(b)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(ra, rb), nil
}

// Allocated returns how many bytes of disk a file really occupies (smaller
// than its length once parts of it have been freed).
func Allocated(path string) (int64, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var high uint32
	r1, _, e := procGetCompressedFileSizeW.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&high)))
	if uint32(r1) == 0xFFFFFFFF {
		if errno, ok := e.(syscall.Errno); ok && errno != 0 {
			return 0, errno
		}
	}
	return int64(high)<<32 | int64(uint32(r1)), nil
}

// MakeSparse marks an open file as sparse so ranges can be deallocated.
func MakeSparse(f *os.File) error {
	var ret uint32
	return windows.DeviceIoControl(windows.Handle(f.Fd()), fsctlSetSparse, nil, 0, nil, 0, &ret, nil)
}

// Punch deallocates [off, off+n) of a sparse file. The file keeps its length;
// the range reads back as zeros and its clusters return to the free pool.
func Punch(f *os.File, off, n int64) error {
	if n <= 0 {
		return nil
	}
	in := struct{ Off, End int64 }{off, off + n}
	var ret uint32
	return windows.DeviceIoControl(windows.Handle(f.Fd()), fsctlSetZeroData,
		(*byte)(unsafe.Pointer(&in)), uint32(unsafe.Sizeof(in)), nil, 0, &ret, nil)
}

// Shrink cuts an open file to size and releases its clusters now. Windows'
// FAT/exFAT driver otherwise keeps a shortened file's clusters allocated
// until the last handle is closed, so the freed space wouldn't show up.
func Shrink(f *os.File, size int64) error {
	if err := f.Truncate(size); err != nil {
		return err
	}
	info := struct{ AllocationSize int64 }{size}
	return windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileAllocationInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
}

// IsSharingViolation reports whether err means another program has the file open.
func IsSharingViolation(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

// Reveal opens Explorer at path (selecting it if it's a file).
func Reveal(path string) error {
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		return exec.Command("explorer.exe", "/select,", path).Start()
	}
	return exec.Command("explorer.exe", path).Start()
}

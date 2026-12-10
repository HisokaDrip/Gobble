//go:build !linux && !windows

package platform

import (
	"errors"
	"os"
)

// Punch is unavailable here; Gobble falls back to truncating from the end.
func Punch(f *os.File, off, n int64) error { return errors.ErrUnsupported }

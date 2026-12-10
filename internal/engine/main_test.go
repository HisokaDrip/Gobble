package engine

import (
	"os"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// Tests that expect "not enough space" shouldn't wait the full settle time.
	settleTime = 1500 * time.Millisecond
	os.Exit(m.Run())
}

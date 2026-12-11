//go:build windows

package platform

import (
	"errors"
	"runtime"
	"sync"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

var procSystemParametersInfoW = windows.NewLazySystemDLL("user32.dll").NewProc("SystemParametersInfoW")

const spiGetScreenReader = 0x0046

// ScreenReaderOn reports whether Windows says a screen reader (Narrator,
// NVDA, JAWS…) is running.
func ScreenReaderOn() bool {
	var on int32
	r, _, _ := procSystemParametersInfoW.Call(spiGetScreenReader, 0, uintptr(unsafe.Pointer(&on)), 0)
	return r != 0 && on != 0
}

var voice struct {
	once sync.Once
	ok   bool
	ch   chan string
}

// Speak reads text aloud with the Windows voice, cutting off anything it was
// still saying. It returns false if no voice is available.
func Speak(text string) bool {
	voice.once.Do(startVoice)
	if !voice.ok {
		return false
	}
	select {
	case voice.ch <- text:
	default: // one request is already waiting; the newest press wins next time
	}
	return true
}

// The voice is a COM object, so it lives on one locked thread for the life
// of the app.
func startVoice() {
	voice.ch = make(chan string, 1)
	ready := make(chan bool)
	go func() {
		runtime.LockOSThread()
		// S_FALSE or "changed mode" just mean COM is already set up on this thread.
		if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
			var oe *ole.OleError
			if !errors.As(err, &oe) || (oe.Code() != 1 && oe.Code() != 0x80010106) {
				ready <- false
				return
			}
		}
		unk, err := oleutil.CreateObject("SAPI.SpVoice")
		if err != nil {
			ready <- false
			return
		}
		sp, err := unk.QueryInterface(ole.IID_IDispatch)
		unk.Release()
		if err != nil {
			ready <- false
			return
		}
		ready <- true
		const async, purgeBeforeSpeak = 1, 2
		for t := range voice.ch {
			oleutil.CallMethod(sp, "Speak", t, async|purgeBeforeSpeak)
		}
	}()
	voice.ok = <-ready
}

//go:build !windows

package platform

// ScreenReaderOn reports whether a screen reader is running (Windows only).
func ScreenReaderOn() bool { return false }

// Speak reads text aloud (Windows only); elsewhere it reports no voice.
func Speak(string) bool { return false }

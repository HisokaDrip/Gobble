//go:build windows

package platform

import "testing"

func TestSpeechAvailable(t *testing.T) {
	t.Logf("screen reader running: %v", ScreenReaderOn())
	if !Speak("Gobble test") {
		t.Skip("no Windows voice on this machine")
	}
}

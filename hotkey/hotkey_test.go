package hotkey

import (
	"encoding/binary"
	"os"
	"testing"
	"time"
)

func TestNewHotkeyListener(t *testing.T) {
	noop := func() {}

	if l, err := NewHotkeyListener("f9", noop); err != nil || l.keyCode != 67 {
		t.Errorf("f9: listener %+v, err %v", l, err)
	}
	if _, err := NewHotkeyListener("F13", noop); err == nil {
		t.Error("F13: expected an error")
	}
	if _, err := NewHotkeyListener("F9", nil); err == nil {
		t.Error("nil callback: expected an error")
	}
}

// feed runs listenDevice on a pipe, writes the events, and counts callbacks.
func feed(t *testing.T, events ...inputEvent) int {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	calls := make(chan struct{}, 10)
	h, err := NewHotkeyListener("F9", func() { calls <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	h.wg.Add(1)
	go h.listenDevice(r)

	for _, ev := range events {
		if err := binary.Write(w, binary.LittleEndian, ev); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	close(h.stopCh)
	h.wg.Wait()
	w.Close()
	return len(calls)
}

func key(code uint16, value int32) inputEvent {
	return inputEvent{Type: EV_KEY, Code: code, Value: value}
}

func TestHotkeyFiresOnPlainKey(t *testing.T) {
	if n := feed(t, key(67, KEY_PRESS), key(67, KEY_RELEASE)); n != 1 {
		t.Errorf("F9: %d callbacks, want 1", n)
	}
}

func TestHotkeyIgnoresModifierCombos(t *testing.T) {
	const leftCtrl, rightAlt, leftMeta = 29, 100, 125
	for _, mod := range []uint16{leftCtrl, rightAlt, leftMeta} {
		n := feed(t, key(mod, KEY_PRESS), key(67, KEY_PRESS), key(67, KEY_RELEASE), key(mod, KEY_RELEASE))
		if n != 0 {
			t.Errorf("modifier %d + F9: %d callbacks, want 0", mod, n)
		}
	}
}

func TestHotkeyWorksAfterModifierReleased(t *testing.T) {
	n := feed(t, key(29, KEY_PRESS), key(29, KEY_RELEASE), key(67, KEY_PRESS))
	if n != 1 {
		t.Errorf("F9 after Ctrl released: %d callbacks, want 1", n)
	}
}

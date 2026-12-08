package tray

import (
	"bytes"
	"runtime"
	"testing"
)

func TestIconBytesValidFormat(t *testing.T) {
	colors := []Color{ColorGreen, ColorAmber, ColorGrey, ColorRed}
	seen := make(map[string]Color, len(colors))

	for _, c := range colors {
		data := IconBytes(c)
		if len(data) < 64 {
			t.Fatalf("icon for %s too small: %d bytes", c, len(data))
		}
		if runtime.GOOS == "windows" {
			if !bytes.HasPrefix(data, []byte{0x00, 0x00, 0x01, 0x00}) {
				t.Fatalf("expected ICO header for %s on Windows", c)
			}
		} else {
			if !bytes.HasPrefix(data, []byte{0x89, 0x50, 0x4E, 0x47}) {
				t.Fatalf("expected PNG header for %s", c)
			}
		}
		if prev, dup := seen[string(data)]; dup {
			t.Fatalf("icon bytes for %s duplicate %s", c, prev)
		}
		seen[string(data)] = c
	}
}

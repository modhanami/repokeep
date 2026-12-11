package tray

import (
	_ "embed"
	"runtime"
)

var (
	//go:embed assets/tray_green.png
	pngGreen []byte
	//go:embed assets/tray_amber.png
	pngAmber []byte
	//go:embed assets/tray_grey.png
	pngGrey []byte
	//go:embed assets/tray_red.png
	pngRed []byte

	//go:embed assets/tray_green.ico
	icoGreen []byte
	//go:embed assets/tray_amber.ico
	icoAmber []byte
	//go:embed assets/tray_grey.ico
	icoGrey []byte
	//go:embed assets/tray_red.ico
	icoRed []byte
)

// IconBytes returns the embedded Keep Tower tray icon for the current OS
// (multi-size 16x16 + 32x32 .ico on Windows, 32x32 .png on macOS and Linux).
func IconBytes(c Color) []byte {
	if runtime.GOOS == "windows" {
		switch c {
		case ColorGreen:
			return icoGreen
		case ColorAmber:
			return icoAmber
		case ColorRed:
			return icoRed
		default:
			return icoGrey
		}
	}
	switch c {
	case ColorGreen:
		return pngGreen
	case ColorAmber:
		return pngAmber
	case ColorRed:
		return pngRed
	default:
		return pngGrey
	}
}

//go:build windows

package tray

import (
	"encoding/binary"

	"fyne.io/systray"

	"github.com/intercarve/tailmix-tray/internal/icon"
	"github.com/intercarve/tailmix-tray/internal/model"
)

// tailmix does not run on Windows yet; this file keeps the tray building
// there so that a Windows port only needs a daemon transport.

func setIdentity() {}

// setIcon wraps the PNG in an ICO container, which Windows requires.
func setIcon(state model.Icon, style icon.Style) { systray.SetIcon(ico(icon.PNG(state, style))) }

// ico wraps one PNG image, which Windows Vista and later accept, in an ICO
// file.
func ico(png []byte) []byte {
	b := make([]byte, 22, 22+len(png))
	binary.LittleEndian.PutUint16(b[2:], 1)   // type: icon
	binary.LittleEndian.PutUint16(b[4:], 1)   // one image
	b[6], b[7] = icon.Size, icon.Size         // width, height (0 would mean 256)
	binary.LittleEndian.PutUint16(b[10:], 1)  // color planes
	binary.LittleEndian.PutUint16(b[12:], 32) // bits per pixel
	binary.LittleEndian.PutUint32(b[14:], uint32(len(png)))
	binary.LittleEndian.PutUint32(b[18:], 22) // image offset
	return append(b, png...)
}

func runPlatform(ready func(), stop <-chan struct{}) error {
	go func() {
		<-stop
		systray.Quit()
	}()
	systray.Run(ready, nil)
	return nil
}

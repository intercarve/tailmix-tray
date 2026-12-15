//go:build darwin && !ios

package tray

import (
	"fyne.io/systray"

	"github.com/intercarve/tailmix-tray/internal/icon"
	"github.com/intercarve/tailmix-tray/internal/model"
)

// setIdentity does nothing: on macOS a title is text shown beside the icon.
func setIdentity() {}

// setIcon uses a template icon, which macOS recolors to suit the menu bar.
func setIcon(state model.Icon, style icon.Style) {
	systray.SetTemplateIcon(icon.PNG(state, icon.Template), icon.PNG(state, style))
}

// runPlatform runs the native event loop on the calling goroutine, which
// must be the main one, until stop is closed.
func runPlatform(ready func(), stop <-chan struct{}) error {
	go func() {
		<-stop
		systray.Quit()
	}()
	systray.Run(ready, nil)
	return nil
}

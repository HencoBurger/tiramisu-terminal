package ui

import (
	"fmt"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"tiramisu/internal/app"
	"tiramisu/internal/stage"
)

var stagePowerIcon = theme.NewThemedResource(fyne.NewStaticResource("stage-power.svg", []byte(
	`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24"><path fill="#000" d="M13 3h-2v10h2V3zm4.83 2.17-1.42 1.42A6.92 6.92 0 0 1 19 12a7 7 0 1 1-11.41-5.42L6.17 5.17A9 9 0 1 0 21 12a8.94 8.94 0 0 0-3.17-6.83z"/></svg>`)))

var stageRotateIcon = theme.NewThemedResource(fyne.NewStaticResource("stage-rotate.svg", []byte(
	`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24"><path fill="#000" d="M7.1 8.5H5.1A8 8 0 0 1 12 4V1l4.5 4.2L12 9.500V6a6 6 0 0 0-4.900 2.500zM9 11h11v10H9V11zm2 2v6h7v-6h-7z"/></svg>`)))

// stageNoteTime is how long the word on a screenshot stays in the status line.
const stageNoteTime = 6 * time.Second

// newButtons makes the column next to the screen: what a phone has on its
// sides and at its bottom, and a camera for any stage.
func (p *stagePanel) newButtons() fyne.CanvasObject {
	key := func(label string, icon fyne.Resource, keys string) fyne.CanvasObject {
		b := widget.NewButtonWithIcon(label, icon, func() {
			p.screen.push(stage.Input{Kind: stage.InputKey, Keys: keys})
			p.focus() // the keyboard stays with the phone
		})
		b.Alignment, b.Importance = widget.ButtonAlignLeading, widget.LowImportance
		p.phoneKeys = append(p.phoneKeys, b)
		return b
	}
	p.phone = container.NewVBox(
		key("Back", theme.NavigateBackIcon(), "back"),
		key("Home", theme.HomeIcon(), "home"),
		key("Recents", theme.CheckButtonIcon(), "recents"),
		widget.NewSeparator(),
		key("Rotate", stageRotateIcon, "rotate"),
		key("Volume up", theme.VolumeUpIcon(), "volumeup"),
		key("Volume down", theme.VolumeDownIcon(), "volumedown"),
		key("Power", stagePowerIcon, "power"),
		widget.NewSeparator(),
	)
	p.shot = widget.NewButtonWithIcon("Screenshot", theme.MediaPhotoIcon(), p.takeScreenshot)
	p.shot.Alignment, p.shot.Importance = widget.ButtonAlignLeading, widget.LowImportance
	p.size = widget.NewButtonWithIcon("Size", theme.ViewFullScreenIcon(), func() {
		c := fyne.CurrentApp().Driver().CanvasForObject(p.size)
		if c == nil {
			return
		}
		at := fyne.CurrentApp().Driver().AbsolutePositionForObject(p.size)
		widget.ShowPopUpMenuAtPosition(p.sizeMenu(), c, at.AddXY(0, p.size.Size().Height))
	})
	p.size.Alignment, p.size.Importance = widget.ButtonAlignLeading, widget.LowImportance
	p.side = container.NewVScroll(container.NewVBox(p.phone, p.size, p.shot))
	return p.side
}

// refreshButtons shows those that fit the stage. The phone's are the user's to
// press only on their turn; a screenshot disturbs nobody.
func (p *stagePanel) refreshButtons() {
	// Showing or hiding something doesn't by itself make room for it.
	defer func() {
		p.side.Content.Refresh()
		p.side.SetMinSize(fyne.NewSize(p.side.Content.MinSize().Width, 0))
		p.root.Refresh()
	}()
	if p.shown == nil || p.replay.open() { // they are for the live picture
		p.side.Hide()
		return
	}
	if ph, ok := p.shown.(interface{ Phone() bool }); ok && ph.Phone() {
		p.phone.Show()
	} else {
		p.phone.Hide()
	}
	if app.StageResizable(p.shown) {
		p.size.Show()
	} else {
		p.size.Hide()
	}
	for _, b := range append([]*widget.Button{p.size}, p.phoneKeys...) {
		if p.control.Taken {
			b.Enable()
		} else {
			b.Disable()
		}
	}
	p.side.Show()
}

// sizeMenu offers sizes for a page or app to adapt to, while it keeps running.
func (p *stagePanel) sizeMenu() *fyne.Menu {
	var items []*fyne.MenuItem
	for _, s := range []struct {
		name string
		w, h int
	}{{"Phone", 390, 844}, {"Tablet", 820, 1180}, {"Laptop", 1280, 800}, {"Large", 1920, 1200}} {
		items = append(items, fyne.NewMenuItem(fmt.Sprintf("%s  ·  %d × %d", s.name, s.w, s.h), func() { p.resize(s.w, s.h) }))
	}
	return fyne.NewMenu("", append(items, fyne.NewMenuItemSeparator(), fyne.NewMenuItem("Fit this tab", func() {
		size := p.screen.Size()
		w, h := stage.FitSize(int(size.Width), int(size.Height))
		p.resize(w, h)
	}))...)
}

func (p *stagePanel) resize(w, h int) {
	go func() {
		err := p.ui.app.StageResize(p.owner, w, h)
		p.ui.do(func() {
			if err != nil {
				p.say("Not resized: " + err.Error())
			}
			p.focus()
		})
	}()
}

func (p *stagePanel) takeScreenshot() {
	p.shot.Disable() // until it is done
	go func() {
		path, copied, err := p.ui.app.StageScreenshot(p.owner)
		p.ui.do(func() {
			p.shot.Enable()
			switch {
			case err != nil:
				p.say("No screenshot: " + err.Error())
			case copied:
				p.say("Screenshot copied, and saved as " + path)
			default:
				p.say("Screenshot saved as " + path)
			}
			p.focus()
		})
	}()
}

// say shows a message in the status line for a while.
func (p *stagePanel) say(msg string) {
	p.note = msg
	p.showStatus()
	time.AfterFunc(stageNoteTime, func() {
		p.ui.do(func() {
			if p.note == msg {
				p.note = ""
				p.showStatus()
			}
		})
	})
}

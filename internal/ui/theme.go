package ui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// tiramisuTheme is the app's dark theme — Fyne's built-in dark variant with a
// warmer accent that echoes the web UI's primary color, and a slightly smaller
// base text size suited to a dense terminal/chat layout.
type tiramisuTheme struct{}

var _ fyne.Theme = tiramisuTheme{}

// App-specific colour names, on top of Fyne's. Three grounds give the window
// its layering: the tab strip is the darkest, panel header bars (chat header,
// editor toolbar) sit slightly above the content, and the content is the
// base — so the active tab, filled with the content colour, reads as
// attached to what's below it.
const (
	colorNameTabStrip  fyne.ThemeColorName = "tiramisuTabStrip"
	colorNameHeaderBar fyne.ThemeColorName = "tiramisuHeaderBar"
)

func (tiramisuTheme) Color(name fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNamePrimary:
		return color.NRGBA{R: 0x8b, G: 0x5c, B: 0xf6, A: 0xff} // violet accent
	case theme.ColorNameBackground:
		return color.NRGBA{R: 0x1e, G: 0x1e, B: 0x22, A: 0xff}
	case colorNameTabStrip:
		return color.NRGBA{R: 0x14, G: 0x14, B: 0x17, A: 0xff}
	case colorNameHeaderBar:
		return color.NRGBA{R: 0x25, G: 0x25, B: 0x2a, A: 0xff}
	case theme.ColorNameForeground:
		return color.NRGBA{R: 0xe6, G: 0xe6, B: 0xea, A: 0xff}
	case theme.ColorNameInputBackground:
		return color.NRGBA{R: 0x2a, G: 0x2a, B: 0x30, A: 0xff}
	case theme.ColorNameButton:
		return color.NRGBA{R: 0x2a, G: 0x2a, B: 0x30, A: 0xff}
	case theme.ColorNameSeparator:
		return color.NRGBA{R: 0x3a, G: 0x3a, B: 0x42, A: 0xff}
	}
	return theme.DarkTheme().Color(name, theme.VariantDark)
}

func (tiramisuTheme) Font(s fyne.TextStyle) fyne.Resource { return theme.DefaultTheme().Font(s) }

// blankIcon is a fully transparent icon used to suppress the tree's disclosure
// arrows (folder state is shown by the open/closed folder icons instead). Only
// the file tree uses MoveDown/NavigateNext, so blanking them is app-safe.
var blankIcon = fyne.NewStaticResource("blank.svg",
	[]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`))

func (tiramisuTheme) Icon(n fyne.ThemeIconName) fyne.Resource {
	switch n {
	case theme.IconNameMoveDown, theme.IconNameNavigateNext:
		return blankIcon
	}
	return theme.DefaultTheme().Icon(n)
}

func (tiramisuTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNameText:
		return 13
	case theme.SizeNamePadding:
		return 3
	case theme.SizeNameInnerPadding:
		return 6
	}
	return theme.DefaultTheme().Size(name)
}

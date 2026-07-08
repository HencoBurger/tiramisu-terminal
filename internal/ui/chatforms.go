package ui

import (
	"encoding/json"
	"image/color"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// showPermissionForm renders the inline Allow/Deny gate for a mutating tool call.
func (c *chatPanel) showPermissionForm(reqID, tool, input string) {
	c.formArea.RemoveAll()

	title := widget.NewLabelWithStyle("Permission required: "+tool, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	body := monospace(input)
	allow := widget.NewButtonWithIcon("Allow", theme.ConfirmIcon(), func() {
		c.ui.app.AgentPermissionDecision(reqID, true)
		c.clearPrompts()
	})
	allow.Importance = widget.HighImportance
	deny := widget.NewButtonWithIcon("Deny", theme.CancelIcon(), func() {
		c.ui.app.AgentPermissionDecision(reqID, false)
		c.clearPrompts()
	})
	card := container.NewVBox(title, body, container.NewHBox(allow, deny))
	c.formArea.Add(framed(card, theme.Color(theme.ColorNameWarning)))
	c.formArea.Refresh()
}

// showTrustForm renders the project-tools trust gate — a one-time approval
// for a repo's .tiramisu toolset, distinct from per-call permissions.
func (c *chatPanel) showTrustForm(reqID, summary string) {
	c.formArea.RemoveAll()

	title := widget.NewLabelWithStyle("Trust project tools?", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	body := widget.NewLabel(summary)
	body.Wrapping = fyne.TextWrapWord
	trust := widget.NewButtonWithIcon("Trust", theme.ConfirmIcon(), func() {
		c.ui.app.AgentPermissionDecision(reqID, true)
		c.clearPrompts()
	})
	trust.Importance = widget.HighImportance
	notNow := widget.NewButtonWithIcon("Not now", theme.CancelIcon(), func() {
		c.ui.app.AgentPermissionDecision(reqID, false)
		c.clearPrompts()
	})
	card := container.NewVBox(title, body, container.NewHBox(trust, notNow))
	c.formArea.Add(framed(card, theme.Color(theme.ColorNamePrimary)))
	c.formArea.Refresh()
}

type askQuestion struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

// showAskForm renders the structured ask_user questions and returns the
// composed answers to the model.
func (c *chatPanel) showAskForm(reqID, payload string) {
	var parsed struct {
		Questions []askQuestion `json:"questions"`
	}
	if json.Unmarshal([]byte(payload), &parsed) != nil || len(parsed.Questions) == 0 {
		return
	}
	c.formArea.RemoveAll()

	rows := container.NewVBox(widget.NewLabelWithStyle("The assistant is asking:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}))
	answerFns := make([]func() string, 0, len(parsed.Questions))
	for _, q := range parsed.Questions {
		question := q
		rows.Add(widget.NewLabel(question.Question))
		if len(question.Options) > 0 {
			radio := widget.NewRadioGroup(question.Options, nil)
			rows.Add(radio)
			answerFns = append(answerFns, func() string {
				return question.Question + ": " + radio.Selected
			})
		} else {
			entry := widget.NewEntry()
			rows.Add(entry)
			answerFns = append(answerFns, func() string {
				return question.Question + ": " + entry.Text
			})
		}
	}
	submit := widget.NewButtonWithIcon("Answer", theme.ConfirmIcon(), func() {
		var b strings.Builder
		for _, fn := range answerFns {
			b.WriteString(fn())
			b.WriteString("\n")
		}
		c.ui.app.AgentAskUserReply(reqID, strings.TrimSpace(b.String()))
		c.clearPrompts()
	})
	submit.Importance = widget.HighImportance
	dismiss := widget.NewButton("Dismiss", func() {
		c.ui.app.AgentAskUserReply(reqID, "")
		c.clearPrompts()
	})
	rows.Add(container.NewHBox(submit, dismiss))
	c.formArea.Add(framed(rows, theme.Color(theme.ColorNameInputBackground)))
	c.formArea.Refresh()
}

// framed puts content on a translucent, outlined card in the given accent color.
func framed(content fyne.CanvasObject, accent color.Color) fyne.CanvasObject {
	bg := canvas.NewRectangle(translucent(accent, 0x22))
	bg.StrokeColor = translucent(accent, 0xbb)
	bg.StrokeWidth = 1
	return container.NewStack(bg, container.NewPadded(content))
}

func translucent(c color.Color, alpha uint8) color.Color {
	r, g, b, _ := c.RGBA()
	return color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: alpha}
}

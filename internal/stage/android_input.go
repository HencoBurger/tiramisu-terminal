package stage

import (
	"encoding/xml"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Android key codes by name. Letters and digits are added below.
var androidKeys = map[string]string{
	"back": "BACK", "home": "HOME", "recents": "APP_SWITCH", "appswitch": "APP_SWITCH", "menu": "MENU",
	"power": "POWER", "volumeup": "VOLUME_UP", "volumedown": "VOLUME_DOWN",
	"return": "ENTER", "enter": "ENTER", "tab": "TAB", "space": "SPACE",
	"escape": "ESCAPE", "esc": "ESCAPE", "backspace": "DEL", "delete": "FORWARD_DEL", "del": "FORWARD_DEL",
	"left": "DPAD_LEFT", "right": "DPAD_RIGHT", "up": "DPAD_UP", "down": "DPAD_DOWN",
	"pageup": "PAGE_UP", "pagedown": "PAGE_DOWN", "movehome": "MOVE_HOME", "end": "MOVE_END",
	"shift": "SHIFT_LEFT", "ctrl": "CTRL_LEFT", "control": "CTRL_LEFT", "alt": "ALT_LEFT", "meta": "META_LEFT",
}

// androidKeyCommand is the device command that presses a key or chord.
func androidKeyCommand(keys string) (string, error) {
	if strings.TrimSpace(keys) == "" {
		return "", errors.New("key needs keys, such as \"back\"")
	}
	if strings.EqualFold(strings.TrimSpace(keys), "rotate") {
		return rotateCmd, nil
	}
	var codes []string
	for _, part := range strings.Split(keys, "+") {
		name := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(part), "_", ""))
		code, ok := androidKeys[name]
		if !ok && len(name) == 1 && (name[0] >= 'a' && name[0] <= 'z' || name[0] >= '0' && name[0] <= '9') {
			code, ok = strings.ToUpper(name), true
		}
		if !ok {
			return "", fmt.Errorf("unknown key %q in %q", part, keys)
		}
		codes = append(codes, "KEYCODE_"+code)
	}
	if len(codes) == 1 {
		return "input keyevent " + codes[0], nil
	}
	return "input keycombination " + strings.Join(codes, " "), nil
}

// rotateCmd turns the phone on its side, or back. An app may not follow.
const rotateCmd = "(settings put system accelerometer_rotation 0; case $(dumpsys display 2>/dev/null | grep -m1 -oE 'mCurrentOrientation=[0-3]') in " +
	"*[13]) settings put system user_rotation 0;; *) settings put system user_rotation 1;; esac)"

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// checkAndroid is Step.check for a touch screen.
func (st Step) checkAndroid(w, h int) error {
	switch st.Action {
	case "move":
		return errors.New("a touch screen has no pointer to move; use click or drag")
	case "key":
		if st.Count < 0 || st.Count > 100 {
			return errors.New("count must be between 1 and 100")
		}
		_, err := androidKeyCommand(st.Keys)
		return err
	}
	if st.Button != "" && st.Button != "left" {
		return errors.New("a touch screen has no buttons; for a long press, click with ms")
	}
	return st.check(w, h)
}

// uiNode is an element in the output of `uiautomator dump`.
type uiNode struct {
	Text       string   `xml:"text,attr"`
	Desc       string   `xml:"content-desc,attr"`
	Hint       string   `xml:"hint,attr"`
	ID         string   `xml:"resource-id,attr"`
	Class      string   `xml:"class,attr"`
	Bounds     string   `xml:"bounds,attr"`
	Clickable  bool     `xml:"clickable,attr"`
	Scrollable bool     `xml:"scrollable,attr"`
	Checkable  bool     `xml:"checkable,attr"`
	Checked    bool     `xml:"checked,attr"`
	Focused    bool     `xml:"focused,attr"`
	Password   bool     `xml:"password,attr"`
	Enabled    bool     `xml:"enabled,attr"`
	Nodes      []uiNode `xml:"node"`
}

var boundsRe = regexp.MustCompile(`^\[(-?\d+),(-?\d+)\]\[(-?\d+),(-?\d+)\]$`)

const maxElements = 200

// describeUI lists the elements worth knowing about, one per line, with the
// centre of each in stage coordinates (device pixels divided by scale).
func describeUI(dump []byte, scale int) (string, error) {
	// The tool prints a status line next to the document.
	start, end := strings.Index(string(dump), "<?xml"), strings.LastIndex(string(dump), "</hierarchy>")
	if start < 0 || end < start {
		return "", fmt.Errorf("the screen's elements can't be read right now: %s", lastLines(string(dump), 2))
	}
	var root struct {
		Nodes []uiNode `xml:"node"`
	}
	if err := xml.Unmarshal(dump[start:end+len("</hierarchy>")], &root); err != nil {
		return "", err
	}
	var lines []string
	var walk func(n uiNode)
	walk = func(n uiNode) {
		if line := n.describe(scale); line != "" {
			lines = append(lines, line)
		}
		for _, c := range n.Nodes {
			walk(c)
		}
	}
	for _, n := range root.Nodes {
		walk(n)
	}
	if len(lines) == 0 {
		return "No elements with text or actions.", nil
	}
	if n := len(lines) - maxElements; n > 0 {
		lines = append(lines[:maxElements], fmt.Sprintf("(%d more)", n))
	}
	return "Elements, with their centre:\n" + strings.Join(lines, "\n"), nil
}

func (n uiNode) describe(scale int) string {
	id := n.ID[strings.LastIndex(n.ID, "/")+1:]
	if n.Text == "" && n.Desc == "" && !n.Clickable && !n.Scrollable && !n.Checkable {
		return ""
	}
	m := boundsRe.FindStringSubmatch(n.Bounds)
	if m == nil {
		return ""
	}
	var b [4]int
	for i := range b {
		b[i], _ = strconv.Atoi(m[i+1])
	}
	if b[2] <= b[0] || b[3] <= b[1] {
		return "" // scrolled out of view
	}
	var s strings.Builder
	fmt.Fprintf(&s, "- %s", n.Class[strings.LastIndex(n.Class, ".")+1:])
	for _, label := range []struct{ name, value string }{{"", n.Text}, {"desc ", n.Desc}, {"hint ", n.Hint}} {
		if label.value != "" && !(label.name != "" && label.value == n.Text) {
			fmt.Fprintf(&s, " %s%q", label.name, label.value)
		}
	}
	if id != "" {
		s.WriteString(" #" + id)
	}
	fmt.Fprintf(&s, " (%d,%d)", (b[0]+b[2])/2/scale, (b[1]+b[3])/2/scale)
	for _, flag := range []struct {
		on   bool
		name string
	}{
		{n.Clickable, "clickable"}, {n.Scrollable, "scrollable"}, {n.Checked, "checked"},
		{n.Checkable && !n.Checked, "unchecked"}, {n.Focused, "focused"}, {n.Password, "password"}, {!n.Enabled, "disabled"},
	} {
		if flag.on {
			s.WriteString(" " + flag.name)
		}
	}
	return s.String()
}

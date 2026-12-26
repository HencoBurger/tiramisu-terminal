package stage

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
)

const mcpInstructions = `A stage is a private screen with one app on it (a web page in Chrome, a desktop app, or an Android app on an emulator), so you can test it like a user: see it, click and type. The user can watch it live in Tiramisu.
Work in a loop: stage_open the app, act with stage_act, and check the returned screenshot before going on. Coordinates are pixels from the top left of the full screenshot. After changing the app's code, call stage_open again to restart it (for a web page, reload it with the key F5 instead).
If something needs the user, such as signing in, a payment or a captcha, call stage_ask_user: they use the stage's mouse and keyboard themselves and hand it back. Never ask for passwords in the chat. The user may have stored logins and keys for this session: stage_secrets lists them, without the values. To sign in, type the username yourself, click the password field, and use {"action":"type","secret":"name"}. Don't try to read a secret's value by other means, and don't type one anywhere the user wouldn't expect. They can also take over on their own; you can't see or use the stage until they hand it back.
Usually one stage is enough. To use apps side by side, such as the rider's and the driver's app, or two users of one site, open more by giving each a short name in stage, and pass that name with every call about it. They run at the same time, so what is done on one can be checked on the other. Without a name you get the stage "main". Close those you no longer need; each emulator takes several GB of memory.
A stage is not a sandbox: the app has the user's files and network. If the app keeps state in the home folder, give it a temporary one (HOME=$(mktemp -d) ./app) unless the user wants their real data used.
Web: pass url. If the server isn't running yet, also pass the command that starts it, such as "npm run dev"; it ends with the stage, and opening the stage again needs the command again. The page fills the screen, without tabs or an address bar: use the goto action to open another address, and the keys F5, alt+Left and ctrl+Tab to reload, go back and switch tabs. The browser starts with an empty profile, so nobody is signed in. Console messages, page errors and failed requests are reported with the screenshots. To check a responsive layout, use the resize action, such as 390x844 for a phone and 820x1180 for a tablet: the page stays open and adapts, as when a browser window is resized. Don't open the stage again for that. stage_look with elements gives exact positions and the state of fields.
Android: pass android with an emulator's name, and a command that installs and starts the app on it, such as "adb install -r app.apk && adb shell am start -n com.example/.MainActivity". ANDROID_SERIAL is set, so adb and Gradle use this emulator; give tools that ignore it (flutter -d) $ANDROID_SERIAL. Starting it takes about a minute; opening it again with another command keeps it running. It starts as a copy of the user's emulator, with the apps and sign-ins on it, so don't act on real accounts beyond what the user asked for. Changes are thrown away when the stage closes. Build long builds before opening the stage.`

type object = map[string]any

// stageProp picks a stage, in every tool about one.
var stageProp = prop("string", "Name of the stage, if you use more than one (default: main)")

func prop(typ, desc string) object { return object{"type": typ, "description": desc} }

func schema(required []string, props object) object {
	s := object{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

var mcpTools = []object{
	{
		"name": "stage_open",
		"description": "Start an app on a stage and return a screenshot. Replaces the app already on that stage; give another name in stage to keep both. " +
			"Opens a web page when url is given, an Android app when android is given, and otherwise a desktop app (X11).",
		"inputSchema": schema(nil, object{
			"stage":           prop("string", "A short name for the stage, to use several side by side (default: main)"),
			"command":         prop("string", "Shell command that starts the app. Desktop: required, in the foreground. Web: the server for url, if it isn't running yet. Android: runs on this computer, to install and start the app"),
			"url":             prop("string", "Web page to open in Chrome, such as http://localhost:3000"),
			"dark":            prop("boolean", "Web: tell the page that the user prefers dark colours (default false)"),
			"android":         prop("string", "Name of the Android emulator (AVD) to use; a wrong name returns the list"),
			"keep_changes":    prop("boolean", "Android: save what happens on the emulator to the user's own copy (default false; only if the user asks for it)"),
			"cwd":             prop("string", "Directory to run it in (default: the current one)"),
			"width":           prop("integer", "Desktop and web: screen width, 320-1920 (default 1280)"),
			"height":          prop("integer", "Desktop and web: screen height, 320-1200 (default 800)"),
			"timeout_seconds": prop("integer", "How long to wait for the app to show (default 30, web with a command 60, Android 180, max 900); raise it if the command builds first"),
		}),
	},
	{
		"name":        "stage_look",
		"description": "Wait for the screen to stop changing and return a screenshot with the list of windows.",
		"inputSchema": schema(nil, object{
			"stage": stageProp,
			"region": object{"type": "array", "items": object{"type": "integer"}, "minItems": 4, "maxItems": 4,
				"description": "[x, y, width, height] to return only part of the screen; on Android at full resolution, for small text"},
			"elements": prop("boolean", "Web and Android: also list the elements on the screen with their text, state and coordinates"),
		}),
		"annotations": object{"readOnlyHint": true},
	},
	{
		"name": "stage_act",
		"description": "Use the mouse (touch on Android) and keyboard, then return a screenshot once the screen stops changing. " +
			"Steps run in order; batch the ones that don't depend on seeing a result in between.",
		"inputSchema": schema([]string{"steps"}, object{
			"stage": stageProp,
			"steps": object{"type": "array", "minItems": 1, "maxItems": maxSteps, "items": schema([]string{"action"}, object{
				"action": object{"type": "string", "enum": []string{"click", "move", "drag", "scroll", "type", "key", "wait", "resize", "goto"}},
				"x":      prop("integer", "click, move, scroll, drag start"),
				"y":      prop("integer", "click, move, scroll, drag start"),
				"to_x":   prop("integer", "drag end"),
				"to_y":   prop("integer", "drag end"),
				"button": object{"type": "string", "enum": []string{"left", "middle", "right"}},
				"count":  prop("integer", "click: 2 for a double click; key: number of presses"),
				"dx":     prop("integer", "scroll: wheel notches to the right"),
				"dy":     prop("integer", "scroll: wheel notches down"),
				"text":   prop("string", "type: the text, entered into whatever has focus (on Android it is pasted; use key for a field that refuses that)"),
				"secret": prop("string", "type: the name of a secret from stage_secrets to type, instead of text. You won't see its value"),
				"keys":   prop("string", "key: a key or chord, such as Return, Escape or ctrl+shift+t; on Android also back, home, recents, volumeup, volumedown, power, and rotate, which turns the phone on its side or back"),
				"url":    prop("string", "goto: the address to open (web only)"),
				"width":  prop("integer", "resize: new screen width, 320-1920; the app keeps running and adapts (web and desktop)"),
				"height": prop("integer", "resize: new screen height, 320-1200"),
				"ms":     prop("integer", "wait: milliseconds; click: how long to hold, for a long press"),
			})},
		}),
	},
	{
		"name": "stage_ask_user",
		"description": "Ask the user to do something on the stage themselves, such as signing in, and wait until they hand it back. Returns a screenshot. " +
			"Without a message: wait for a user who has already taken over.",
		"inputSchema": schema(nil, object{"stage": stageProp, "message": prop("string", "What they should do, in a sentence or two")}),
	},
	{
		"name":        "stage_secrets",
		"description": "List the logins and keys the user stored for this session: names, usernames and where they can be used, not the values. On a web page, a login's password can only be typed into a password field.",
		"inputSchema": schema(nil, object{}),
		"annotations": object{"readOnlyHint": true},
	},
	{
		"name":        "stage_logs",
		"description": "Return the last lines the app printed (stdout and stderr) and whether it is still running.",
		"inputSchema": schema(nil, object{"stage": stageProp, "lines": prop("integer", "How many lines (default 100, max 1000)")}),
		"annotations": object{"readOnlyHint": true},
	},
	{
		"name":        "stage_close",
		"description": "End the app and its stage.",
		"inputSchema": schema(nil, object{"stage": stageProp}),
	},
}

// ServeMCP is an MCP server on stdin/stdout whose tools drive the stage of the
// Tiramisu terminal it runs in. Started anywhere else it offers no tools, so
// it can be registered for every project.
func ServeMCP(in io.Reader, out io.Writer) error {
	sock, owner := os.Getenv(SockEnv), os.Getenv(OwnerEnv)
	tools := mcpTools
	if sock == "" || owner == "" {
		tools = []object{}
	}

	var outMu sync.Mutex
	enc := json.NewEncoder(out)
	send := func(id json.RawMessage, key string, v any) {
		outMu.Lock()
		defer outMu.Unlock()
		_ = enc.Encode(object{"jsonrpc": "2.0", "id": id, key: v})
	}
	fail := func(id json.RawMessage, code int, msg string) {
		send(id, "error", object{"code": code, "message": msg})
	}

	// Tool calls run off the read loop so that pings are answered meanwhile.
	var calls sync.WaitGroup
	defer calls.Wait()
	// Waiting for the user ends when the client cancels it or is gone.
	var waitMu sync.Mutex
	waiting := map[string]context.CancelFunc{}
	cancelWait := func(id string) {
		waitMu.Lock()
		defer waitMu.Unlock()
		for w, cancel := range waiting {
			if id == "" || id == w {
				cancel()
			}
		}
	}
	defer cancelWait("")
	r := bufio.NewReader(in)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 1 {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &msg) != nil {
				fail(json.RawMessage("null"), -32700, "parse error")
			} else if msg.Method == "notifications/cancelled" {
				var p struct {
					ID json.RawMessage `json:"requestId"`
				}
				if json.Unmarshal(msg.Params, &p) == nil && len(p.ID) > 0 {
					cancelWait(string(p.ID))
				}
			} else if len(msg.ID) > 0 && msg.Method != "" { // notifications need no answer
				switch msg.Method {
				case "initialize":
					var p struct {
						ProtocolVersion string `json:"protocolVersion"`
					}
					_ = json.Unmarshal(msg.Params, &p)
					res := object{
						"protocolVersion": negotiate(p.ProtocolVersion),
						"capabilities":    object{"tools": object{}},
						"serverInfo":      object{"name": "tiramisu", "version": "1"},
					}
					if len(tools) > 0 {
						res["instructions"] = mcpInstructions
					}
					send(msg.ID, "result", res)
				case "ping":
					send(msg.ID, "result", object{})
				case "tools/list":
					send(msg.ID, "result", object{"tools": tools})
				case "tools/call":
					var p struct {
						Name string          `json:"name"`
						Args json.RawMessage `json:"arguments"`
					}
					if json.Unmarshal(msg.Params, &p) != nil || !hasTool(tools, p.Name) {
						fail(msg.ID, -32602, "unknown tool")
						break
					}
					ctx, cancel := context.WithCancel(context.Background())
					if p.Name == "stage_ask_user" {
						waitMu.Lock()
						waiting[string(msg.ID)] = cancel
						waitMu.Unlock()
					}
					calls.Add(1)
					go func() {
						defer calls.Done()
						defer func() {
							waitMu.Lock()
							delete(waiting, string(msg.ID))
							waitMu.Unlock()
							cancel()
						}()
						dir, _ := os.Getwd()
						rep, err := call(ctx, sock, Request{Owner: owner, Tool: p.Name, Args: p.Args, Dir: dir, Env: os.Environ()})
						if err != nil {
							rep = Reply{Error: err.Error()}
						}
						send(msg.ID, "result", toolResult(rep))
					}()
				default:
					fail(msg.ID, -32601, "method not found")
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// negotiate answers with the client's protocol version when it is one this
// server speaks, else the newest of those.
func negotiate(v string) string {
	switch v {
	case "2024-11-05", "2025-03-26", "2025-06-18":
		return v
	}
	return "2025-06-18"
}

func hasTool(tools []object, name string) bool {
	for _, t := range tools {
		if t["name"] == name {
			return true
		}
	}
	return false
}

func toolResult(rep Reply) object {
	if rep.Error != "" {
		return object{"isError": true, "content": []object{{"type": "text", "text": rep.Error}}}
	}
	content := []object{{"type": "text", "text": rep.Text}}
	if len(rep.PNG) > 0 {
		content = append(content, object{"type": "image", "mimeType": "image/png", "data": rep.PNG})
	}
	return object{"content": content}
}

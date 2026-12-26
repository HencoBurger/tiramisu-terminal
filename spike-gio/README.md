# spike-gio

Evaluates Gio as a replacement for the Fyne rendering layer. Isolated in its own
module on purpose: Gio pulls a sizeable dependency tree, and nothing should land
in the product go.mod until the decision is made.

## cmd/render — crispness, runs anywhere with EGL

Rasterizes a terminal-shaped grid through Gio's GPU pipeline at a chosen device
scale and writes a PNG. No X11, no window, no compositor.

    go run ./cmd/render -scale 1.5 -out gio15.png

## cmd/keys — modifiers and Tab, needs two dev packages

Interactive window that logs every key event with its modifiers. Needs headers
Gio's X11 backend links against:

    sudo apt install libxkbcommon-x11-dev libx11-xcb-dev
    go run ./cmd/keys -keys

Press Tab, Shift+Tab and Shift+Arrow: each should print with its modifier set.

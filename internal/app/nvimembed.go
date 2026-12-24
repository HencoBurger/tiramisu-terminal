package app

import (
	"log"
	"os"
	"os/exec"

	"github.com/neovim/go-client/nvim"
)

// StartEmbeddedNvim launches `nvim --embed` in workDir and returns a NvimClient
// whose single msgpack-RPC connection carries BOTH the UI redraw stream (via
// nvim_ui_attach — the caller attaches once it knows the grid size) and the
// normal RPC used elsewhere (OpenFile, buffer autocmds, colorscheme, plugins).
// This replaces the PTY + terminal-emulator display path with a direct render.
//
//   - onRedraw receives nvim's batched "redraw" UI events. Registered before the
//     caller attaches so no frame is missed.
//   - onBuf receives buffer-list autocmd notifications (same as DialNvim).
//   - onExit fires once when the nvim process exits (crash or :q), so the UI can
//     offer a restart.
//   - tabID names the tab the process belongs to, for memory accounting.
//   - rtp (may be "") is prepended to packpath+runtimepath so the bundled
//     colorscheme and neo-tree/telescope load — same dir EnsureEditorTheme and
//     EnsureEditorPlugins use.
func StartEmbeddedNvim(tabID, workDir, rtp string,
	onRedraw func(updates ...[]interface{}),
	onBuf func(event, file string, modified bool),
	onExit func()) (*NvimClient, error) {

	args := []string{"--embed"}
	if rtp != "" {
		// runtimepath (NOT packpath) so the bundled colorscheme under rtp/colors
		// loads, WITHOUT auto-loading rtp/pack/*/start plugins at startup.
		// EnableEditorPlugins packadds those at runtime, and its "did the user
		// already configure neo-tree?" guard depends on the bundled plugins not
		// being loadable before it runs — otherwise our setup() (ASCII icons) is
		// skipped and neo-tree falls back to its Nerd-Font defaults (tofu).
		args = append(args, "--cmd", "set runtimepath^="+rtp)
	}
	cmd := exec.Command("nvim", args...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "COLORTERM=truecolor")

	// We drive the connection ourselves (rather than nvim.NewChildProcess) so we
	// own the exec.Cmd and can Wait on it for exit/crash detection.
	inw, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	outr, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	scope := isolateChild("editor", tabID, cmd.Process.Pid)

	v, err := nvim.New(outr, inw, inw, log.Printf)
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}
	if onRedraw != nil {
		if err := v.RegisterHandler("redraw", onRedraw); err != nil {
			_ = v.Close()
			_ = cmd.Process.Kill()
			return nil, err
		}
	}
	go func() { _ = v.Serve() }()
	go func() {
		_ = cmd.Wait()
		releaseScope(scope)
		if onExit != nil {
			onExit()
		}
	}()

	c := &NvimClient{v: v}
	// Keymaps/options + buffer autocmds run over RPC (the serve loop is up).
	// Best-effort: on failure the editor still renders, just without the maps.
	if err := configureClient(v, onBuf); err != nil {
		log.Printf("embed nvim: configure failed: %v", err)
	}
	return c, nil
}

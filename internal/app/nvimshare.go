package app

import (
	"errors"
	"io"
	"log"
	"os"
	"time"

	"github.com/neovim/go-client/nvim"
)

// One nvim can have several screens: this window's, and that of a laptop (see
// package remote). nvim makes its grid as large as the smallest of them, so the
// one that isn't in use claims to be huge. They tell each other through nvim
// who is.

const farCallTimeout = 20 * time.Second

// hugeCols and hugeRows are what a screen that isn't in use asks for.
const hugeCols, hugeRows = 1000, 400

// NvimShare is what a screen of a shared nvim hears.
type NvimShare struct {
	OnRedraw func(updates ...[]interface{})
	OnTurn   func(mine bool)   // who decides on the size, from now on
	OnYank   func(text string) // something was copied to the system clipboard
}

// ConnectNvim makes a client of an nvim that is elsewhere, on a connection to
// its Address. gone is closed once the connection has ended.
func ConnectNvim(conn io.ReadWriteCloser, s NvimShare) (c *NvimClient, gone <-chan struct{}, err error) {
	v, err := nvim.New(conn, conn, conn, log.Printf)
	if err != nil {
		return nil, nil, err
	}
	c = &NvimClient{v: v, timeout: farCallTimeout}
	done := make(chan struct{})
	if err = v.RegisterHandler("redraw", s.OnRedraw); err == nil {
		err = v.RegisterHandler("tiramisu_yank", s.OnYank)
	}
	go func() {
		_ = v.Serve()
		close(done)
	}()
	if err == nil {
		err = c.ShareSize(s.OnTurn)
	}
	if err == nil {
		// "+y copies on the computer nvim is on; the text has to come here too.
		err = c.lua(`
local chan = ...
vim.api.nvim_create_autocmd('TextYankPost', { callback = function()
  local e = vim.v.event
  if e.regname ~= '+' and e.regname ~= '*' then return end
  local text = table.concat(e.regcontents, '\n') .. (e.regtype == 'V' and '\n' or '')
  return not pcall(vim.rpcnotify, chan, 'tiramisu_yank', text) -- true removes it
end })
return true`, v.ChannelID())
	}
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return c, done, nil
}

func (c *NvimClient) lua(code string, args ...interface{}) error {
	var ok bool
	return c.call(func(v *nvim.Nvim) error { return v.ExecLua(code, &ok, args...) })
}

// ShareSize calls onTurn when this screen, or another one, takes its turn. When
// another one goes away, it is this one's.
func (c *NvimClient) ShareSize(onTurn func(mine bool)) error {
	c.mu.Lock()
	v := c.v
	c.mu.Unlock()
	if v == nil {
		return errors.New("nvim client is not connected")
	}
	me := v.ChannelID()
	if err := v.RegisterHandler("tiramisu_turn", func(whose int) { onTurn(whose == me) }); err != nil {
		return err
	}
	return c.lua(`
local chan = ...
vim.api.nvim_create_autocmd('UILeave', { callback = function()
  if vim.v.event.chan == chan then return true end
  return not pcall(vim.rpcnotify, chan, 'tiramisu_turn', chan)
end })
return true`, me)
}

// TakeTurn makes this screen the one that decides on the size.
func (c *NvimClient) TakeTurn() {
	c.mu.Lock()
	v := c.v
	c.mu.Unlock()
	if v != nil {
		_ = c.lua(`vim.rpcnotify(0, 'tiramisu_turn', ...) return true`, v.ChannelID())
	}
}

// YieldSize lets the other screens decide on the size.
func (c *NvimClient) YieldSize() { _ = c.ResizeUI(hugeCols, hugeRows) }

// Address is the socket on which nvim takes other clients. Only this user can
// use it.
func (c *NvimClient) Address() (string, error) {
	var addr string
	err := c.call(func(v *nvim.Nvim) error {
		return v.ExecLua(`return vim.v.servername ~= '' and vim.v.servername or vim.fn.serverstart()`, &addr)
	})
	if err == nil {
		if _, serr := os.Stat(addr); serr != nil {
			err = serr
		}
	}
	return addr, err
}

// Paste inserts text as if it was pasted into the window.
func (c *NvimClient) Paste(text string) {
	_ = c.call(func(v *nvim.Nvim) error { _, err := v.Paste(text, true, -1); return err })
}

// HasRipgrep is HaveRipgrep for the computer nvim is on.
func (c *NvimClient) HasRipgrep() bool {
	var n int
	_ = c.call(func(v *nvim.Nvim) error { return v.Call("executable", &n, "rg") })
	return n == 1
}

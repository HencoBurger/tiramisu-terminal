package ui

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"fyne.io/fyne/v2/container"

	"tiramisu/internal/app"
	"tiramisu/internal/remote"
)

// An editor of another computer: the nvim over there gets one more screen, here.

// newRemoteEditor is an editor tab for the nvim of a tab of another computer.
func newRemoteEditor(u *UI, st *TabState) (*idePanel, error) {
	ge, err := newGridEditor()
	if err != nil {
		return nil, err
	}
	ge.far = true
	p := &idePanel{ui: u, tab: st, far: true, useEmbed: true, embed: ge}
	p.editorArea = container.NewStack(ge)
	p.editor = container.NewBorder(headerBar(p.buildToolbar()), nil, nil, nil, p.editorArea)
	p.root = container.NewStack(p.editor)
	return p, nil
}

// remoteEditor is the body of a remotePanel with an editor.
type remoteEditor struct {
	*idePanel
	status func(connected, ended bool, problem string)
	cancel context.CancelFunc
}

func (r *remoteEditor) show() {
	if r.cancel != nil {
		return
	}
	var ctx context.Context
	ctx, r.cancel = context.WithCancel(context.Background())
	go r.tab.Remote.Follow(ctx, r.tab.ID, r.status, r.serve)
}

func (r *remoteEditor) serve(ch *remote.Channel) {
	client, gone, err := app.ConnectNvim(ch, app.NvimShare{
		OnRedraw: r.embed.onRedraw, OnTurn: r.embed.onTurn, OnYank: r.embed.onYank})
	if err != nil {
		debugf("remote editor %s: %v", r.tab.ID, err)
		return
	}
	r.mu.Lock()
	r.client = client
	r.mu.Unlock()
	r.embed.attach(client)
	client.TakeTurn()
	alive := time.NewTicker(time.Second)
	defer alive.Stop()
	for {
		select {
		case <-gone:
		case <-alive.C:
			if client.Alive() {
				continue
			}
			// A call failed: begin again.
		}
		break
	}
	r.mu.Lock()
	r.client = nil
	r.mu.Unlock()
	client.Close()
	ch.Close()
	<-gone
}

// hide leaves it connected: coming back should be instant.
func (r *remoteEditor) hide() {}

func (r *remoteEditor) close() {
	if r.cancel != nil {
		r.cancel()
	}
	r.embed.close()
}

// serveEditor gives the viewer a connection to the tab's nvim.
func (h remoteHost) serveEditor(p *idePanel) (func(*remote.Channel), error) {
	h.ui.doAndWait(func() {
		p.mu.Lock()
		gone := p.nvimGone
		p.mu.Unlock()
		if gone {
			p.restart()
		} else {
			p.onShow() // starts it, if it isn't running
		}
	})
	var client *app.NvimClient
	for end := time.Now().Add(10 * time.Second); client == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			return nil, errors.New("The editor didn't start. Is Neovim installed on the other computer?")
		}
		client = p.currentClient()
	}
	addr, err := client.Address()
	if err != nil {
		return nil, err
	}
	return func(ch *remote.Channel) {
		c, err := net.Dial("unix", addr)
		if err != nil {
			debugf("remote editor: %v", err)
			return
		}
		go func() {
			_, _ = io.Copy(ch, c)
			ch.Close()
		}()
		_, _ = io.Copy(c, ch)
		c.Close()
	}, nil
}

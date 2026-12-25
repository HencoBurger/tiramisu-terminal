//go:build !linux

package stage

import (
	"context"
	"errors"
)

// Stage is only available on Linux; elsewhere Open fails and none ever exists.
type Stage struct {
	Command       string
	Width, Height int
}

func Open(context.Context, Options) (*Stage, error) {
	return nil, errors.New("stages need Linux")
}

func (s *Stage) Done() <-chan struct{}       { return nil }
func (s *Stage) Closed() bool                { return true }
func (s *Stage) Capture() (*Frame, error)    { return nil, ErrClosed }
func (s *Stage) Look() (*Frame, bool, error) { return nil, false, ErrClosed }
func (s *Stage) Act([]Step) error            { return ErrClosed }
func (s *Stage) Logs(int) string             { return "" }
func (s *Stage) NewLogs(int) string          { return "" }
func (s *Stage) Status() string              { return "" }
func (s *Stage) Close()                      {}

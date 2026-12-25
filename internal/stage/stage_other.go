//go:build !linux

package stage

import (
	"context"
	"errors"
)

func Open(context.Context, Options) (Stage, error) { return nil, errors.New("stages need Linux") }

func Rerun(context.Context, Stage, Options) (bool, error) { return false, nil }

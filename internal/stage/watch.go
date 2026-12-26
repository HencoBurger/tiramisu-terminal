package stage

import "context"

type watchKey struct{}

// WatchSteps returns a context for Act that has fn called right before each
// step is performed, while the screen still shows what the step is aimed at.
// fn may Capture the stage, but not Act on it.
func WatchSteps(ctx context.Context, fn func(Step)) context.Context {
	return context.WithValue(ctx, watchKey{}, fn)
}

func watcher(ctx context.Context) func(Step) {
	if fn, ok := ctx.Value(watchKey{}).(func(Step)); ok {
		return fn
	}
	return func(Step) {}
}

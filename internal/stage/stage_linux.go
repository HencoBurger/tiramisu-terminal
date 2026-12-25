package stage

import "context"

// Open starts a stage and waits for the app to show itself. An app that is slow
// or has already ended is not an error: the stage is returned, and Status tells.
func Open(ctx context.Context, o Options) (Stage, error) {
	if err := o.normalize(); err != nil {
		return nil, err
	}
	if o.AVD != "" {
		s, err := openAndroid(ctx, o)
		if err != nil {
			return nil, err // not s: a nil *android is not a nil Stage
		}
		return s, nil
	}
	if o.URL != "" {
		s, err := openWeb(ctx, o)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
	s, err := openDesktop(ctx, o)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Rerun runs a new command on an open stage if that does the same as opening
// it again, only faster: an emulator needn't start up anew. It reports whether
// it did.
func Rerun(ctx context.Context, s Stage, o Options) (bool, error) {
	if err := o.normalize(); err != nil {
		return false, err
	}
	a, ok := s.(*android)
	if !ok || a.Closed() || a.avd != o.AVD || a.keep != o.Keep {
		return false, nil
	}
	return true, a.run(ctx, o)
}

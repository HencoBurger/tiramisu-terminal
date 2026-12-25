//go:build !linux

package app

type keyring struct{}

func (keyring) load(string) ([]byte, error) { return nil, nil }
func (keyring) save(string, []byte) error   { return errNoKeyring }
func (keyring) remove(string) error         { return nil }

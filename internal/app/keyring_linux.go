package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"
)

// keyring keeps each session's secrets as one item in the desktop's keyring
// (org.freedesktop.secrets: GNOME Keyring, KWallet, KeePassXC), which encrypts
// them on disk and is unlocked when the user logs in.
type keyring struct{}

const (
	keyringService = "org.freedesktop.secrets"
	keyringPath    = dbus.ObjectPath("/org/freedesktop/secrets")
	keyringIface   = "org.freedesktop.Secret."

	keyringTimeout = 2 * time.Minute // the user may have to type a password
)

type keyringSecret struct {
	Session     dbus.ObjectPath
	Params      []byte
	Value       []byte
	ContentType string
}

func keyringAttributes(session string) map[string]string {
	return map[string]string{"application": "tiramisu", "kind": "session-secrets", "session": session}
}

type keyringConn struct {
	conn    *dbus.Conn
	ctx     context.Context
	session dbus.ObjectPath
}

func openKeyring() (*keyringConn, func(), error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errNoKeyring, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), keyringTimeout)
	k := &keyringConn{conn: conn, ctx: ctx}
	done := func() { cancel(); conn.Close() }
	var out dbus.Variant
	// "plain" is unencrypted between this process and the keyring only.
	if err := k.call(keyringPath, "Service.OpenSession", "plain", dbus.MakeVariant("")).Store(&out, &k.session); err != nil {
		done()
		return nil, nil, fmt.Errorf("%w: %w", errNoKeyring, err)
	}
	return k, done, nil
}

func (k *keyringConn) call(path dbus.ObjectPath, method string, args ...any) *dbus.Call {
	return k.conn.Object(keyringService, path).CallWithContext(k.ctx, keyringIface+method, 0, args...)
}

// find returns the item of a session, unlocked, or "" if there is none. Only an
// item that exists is worth asking the user to unlock the keyring for.
func (k *keyringConn) find(session string) (dbus.ObjectPath, error) {
	var open, locked []dbus.ObjectPath
	if err := k.call(keyringPath, "Service.SearchItems", keyringAttributes(session)).Store(&open, &locked); err != nil {
		return "", err
	}
	if len(open) > 0 {
		return open[0], nil
	}
	if len(locked) > 0 {
		return locked[0], k.unlock(locked[0])
	}
	return "", nil
}

func (k *keyringConn) unlock(path dbus.ObjectPath) error {
	var open []dbus.ObjectPath
	var prompt dbus.ObjectPath
	if err := k.call(keyringPath, "Service.Unlock", []dbus.ObjectPath{path}).Store(&open, &prompt); err != nil {
		return err
	}
	return k.prompt(prompt)
}

// prompt lets the keyring ask the user something, if it wants to.
func (k *keyringConn) prompt(path dbus.ObjectPath) error {
	if path == "/" || path == "" {
		return nil
	}
	if err := k.conn.AddMatchSignal(dbus.WithMatchObjectPath(path), dbus.WithMatchInterface(keyringIface+"Prompt")); err != nil {
		return err
	}
	signals := make(chan *dbus.Signal, 4)
	k.conn.Signal(signals)
	defer k.conn.RemoveSignal(signals)
	if err := k.call(path, "Prompt.Prompt", "").Err; err != nil {
		return err
	}
	for {
		select {
		case sig, ok := <-signals:
			if !ok {
				return errors.New("the keyring went away")
			}
			if sig.Path != path || sig.Name != keyringIface+"Prompt.Completed" {
				continue
			}
			if dismissed, _ := sig.Body[0].(bool); dismissed {
				return errors.New("the keyring is locked")
			}
			return nil
		case <-k.ctx.Done():
			return errors.New("the keyring is locked")
		}
	}
}

func (keyring) load(session string) ([]byte, error) {
	k, done, err := openKeyring()
	if err != nil {
		return nil, err
	}
	defer done()
	item, err := k.find(session)
	if err != nil || item == "" {
		return nil, err
	}
	var s keyringSecret
	if err := k.call(item, "Item.GetSecret", k.session).Store(&s); err != nil {
		return nil, err
	}
	return s.Value, nil
}

func (keyring) save(session string, data []byte) error {
	k, done, err := openKeyring()
	if err != nil {
		return err
	}
	defer done()
	var col, item, prompt dbus.ObjectPath
	if err := k.call(keyringPath, "Service.ReadAlias", "default").Store(&col); err != nil {
		return err
	}
	if col == "/" {
		return errors.New("your keyring has no default collection yet; create one in the Passwords and Keys app")
	}
	if err := k.unlock(col); err != nil {
		return err
	}
	props := map[string]dbus.Variant{
		keyringIface + "Item.Label":      dbus.MakeVariant("Tiramisu session secrets"),
		keyringIface + "Item.Attributes": dbus.MakeVariant(keyringAttributes(session)),
	}
	secret := keyringSecret{Session: k.session, Params: []byte{}, Value: data, ContentType: "application/json"}
	if err := k.call(col, "Collection.CreateItem", props, secret, true).Store(&item, &prompt); err != nil {
		return err
	}
	return k.prompt(prompt)
}

func (keyring) remove(session string) error {
	k, done, err := openKeyring()
	if err != nil {
		return err
	}
	defer done()
	item, err := k.find(session)
	if err != nil || item == "" {
		return err
	}
	var prompt dbus.ObjectPath
	if err := k.call(item, "Item.Delete").Store(&prompt); err != nil {
		return err
	}
	return k.prompt(prompt)
}

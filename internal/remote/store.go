// Package remote lets one Tiramisu use the terminals and websites of another.
//
// The main computer runs a Server, on its Tailscale address only. A laptop has
// a Link to it. Both ends hold a key: a device gets in only if its key was
// stored when it was paired, and a laptop talks only to the key it paired with.
// Every request has a TLS connection of its own, so a busy terminal doesn't
// hold up another one.
package remote

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base32"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Device is a computer that may use this one.
type Device struct {
	Key    string `json:"key"` // see keyOf
	Name   string `json:"name"`
	Paired int64  `json:"paired"`
}

// Forward makes a port of the other computer available on this one.
type Forward struct {
	Port int `json:"port"`
}

// Computer is one this computer may use.
type Computer struct {
	Key      string    `json:"key"`
	Name     string    `json:"name"`
	Addr     string    `json:"addr"`
	Forwards []Forward `json:"forwards,omitempty"`
}

// Config is what is remembered between runs.
type Config struct {
	Enabled   bool       `json:"enabled"` // others may use this computer
	Devices   []Device   `json:"devices,omitempty"`
	Computers []Computer `json:"computers,omitempty"`
}

func (c Config) device(key string) (Device, bool) {
	for _, d := range c.Devices {
		if d.Key == key {
			return d, true
		}
	}
	return Device{}, false
}

// Store keeps the Config and this computer's key in a folder. The file is read
// every time, as another window may have changed it.
type Store struct {
	dir string
	mu  sync.Mutex
}

func NewStore(dir string) *Store { return &Store{dir: dir} }

func (s *Store) path() string { return filepath.Join(s.dir, "remote.json") }

func (s *Store) Load() (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *Store) load() (Config, error) {
	var c Config
	data, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", s.path(), err)
	}
	return c, nil
}

// Update changes the stored Config.
func (s *Store) Update(change func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.load()
	if err != nil {
		return err
	}
	change(&c)
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, "remote-*.tmp") // only the user can read it
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path())
}

// certificate holds this computer's key, which is made the first time.
func (s *Store) certificate() (tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.dir, "remote-key.pem")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if data, err = newKey(path); errors.Is(err, os.ErrExist) {
			data, err = os.ReadFile(path) // another window was first
		}
	}
	if err != nil {
		return tls.Certificate{}, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return tls.Certificate{}, fmt.Errorf("%s is damaged", path)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("%s: %w", path, err)
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return tls.Certificate{}, fmt.Errorf("%s holds another kind of key", path)
	}
	// Only the key counts, so the certificate around it can be a new one.
	t := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<33, 0)}
	der, err := x509.CreateCertificate(rand.Reader, t, t, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

func newKey(path string) ([]byte, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(data)
	return data, errors.Join(err, f.Close())
}

var base32Text = base32.StdEncoding.WithPadding(base32.NoPadding)

// keyOf names the key in a certificate.
func keyOf(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return base32Text.EncodeToString(sum[:])
}

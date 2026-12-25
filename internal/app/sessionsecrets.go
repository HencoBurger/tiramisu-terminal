package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"tiramisu/internal/stage"
)

// Session secrets: logins and keys the user keeps with a session, for the
// Claude CLI and the apps it tests. Claude gets to know their names. It can have
// a value typed on a stage without seeing it; only one that the user passes to
// the terminals as an environment variable is within its reach.

// SessionSecret is a login or a key.
type SessionSecret struct {
	Name     string `json:"name"`
	Login    bool   `json:"login"` // a password with a username; else a key or token
	Username string `json:"username,omitempty"`
	Value    string `json:"value"`
	// Site is the host a web page must be from to have the value typed into it;
	// "" allows only pages on this computer.
	Site  string    `json:"site,omitempty"`
	Env   string    `json:"env,omitempty"` // the variable to pass it in
	EnvTo SecretEnv `json:"envTo,omitempty"`
}

// SecretEnv says which programs get a secret in their environment.
type SecretEnv string

const (
	SecretEnvNone     SecretEnv = ""
	SecretEnvStage    SecretEnv = "stage"    // the app on the stage
	SecretEnvTerminal SecretEnv = "terminal" // that, and the session's terminals
)

var errNoKeyring = errors.New("there is no system keyring to keep secrets in")

// secretVault keeps one blob per session, somewhere safe.
type secretVault interface {
	load(session string) ([]byte, error) // nil if there is none
	save(session string, data []byte) error
	remove(session string) error
}

type sessionSecrets struct {
	mu    sync.Mutex
	vault secretVault // nil is the keyring
	known map[string][]SessionSecret
	// After a failure, such as a keyring the user didn't unlock, they are left
	// alone for a while.
	failed error
	retry  time.Time
}

const secretsRetry = 30 * time.Second

func (s *sessionSecrets) store() secretVault {
	if s.vault == nil {
		return keyring{}
	}
	return s.vault
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s *SessionSecret) normalize() error {
	s.Name, s.Username, s.Env = strings.TrimSpace(s.Name), strings.TrimSpace(s.Username), strings.TrimSpace(s.Env)
	switch {
	case s.Name == "":
		return errors.New("give the secret a name")
	case len(s.Name) > 64 || strings.ContainsAny(s.Name, "\"\n\r\t"):
		return errors.New("the name must be short and without quotes")
	case s.Value == "":
		return fmt.Errorf("%s has no value", s.Name)
	case len(s.Value) > 10000 || strings.ContainsRune(s.Value, 0):
		return fmt.Errorf("the value of %s is too long", s.Name)
	case s.EnvTo != SecretEnvNone && (!envNameRe.MatchString(s.Env) || strings.HasPrefix(s.Env, "TIRAMISU_")):
		return errors.New("give a variable name of letters, digits and _, such as API_KEY")
	}
	if !s.Login {
		s.Username = ""
	}
	if s.EnvTo == SecretEnvNone {
		s.Env = ""
	}
	site, err := stage.SecretSite(s.Site)
	s.Site = site
	return err
}

// SessionSecrets returns the secrets of a session.
func (a *App) SessionSecrets(id string) ([]SessionSecret, error) {
	if id == "" {
		return nil, nil
	}
	s := &a.secrets
	s.mu.Lock()
	defer s.mu.Unlock()
	if list, ok := s.known[id]; ok {
		return slices.Clone(list), nil
	}
	if s.failed != nil && time.Now().Before(s.retry) {
		return nil, s.failed
	}
	data, err := s.store().load(id)
	s.failed, s.retry = err, time.Now().Add(secretsRetry)
	if err != nil {
		return nil, err
	}
	var list []SessionSecret
	if len(data) > 0 {
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, errors.New("the secrets kept for this session can't be read")
		}
	}
	s.remember(id, list)
	return slices.Clone(list), nil
}

func (s *sessionSecrets) remember(id string, list []SessionSecret) {
	if s.known == nil {
		s.known = map[string][]SessionSecret{}
	}
	s.known[id] = slices.Clone(list)
}

// SetSessionSecrets replaces the secrets of a session.
func (a *App) SetSessionSecrets(id string, list []SessionSecret) error {
	if id == "" {
		return errors.New("no session")
	}
	list = slices.Clone(list)
	names := map[string]bool{}
	for i := range list {
		if err := list[i].normalize(); err != nil {
			return err
		}
		key := strings.ToLower(list[i].Name)
		if names[key] {
			return fmt.Errorf("there already is a secret named %s", list[i].Name)
		}
		names[key] = true
	}
	s := &a.secrets
	s.mu.Lock()
	defer s.mu.Unlock()
	var err error
	if len(list) == 0 {
		err = s.store().remove(id)
	} else {
		var data []byte
		if data, err = json.Marshal(list); err == nil {
			err = s.store().save(id, data)
		}
	}
	if err != nil {
		return err
	}
	s.remember(id, list)
	return nil
}

// SecretEnv returns the variables a session's secrets are passed in: to its
// terminals, or to an app on a stage, which gets those meant for either.
func (a *App) SecretEnv(id string, terminal bool) []string {
	list, err := a.SessionSecrets(id)
	if err != nil {
		log.Printf("[secrets] %v", err)
	}
	var env []string
	for _, s := range list {
		if s.EnvTo == SecretEnvNone || terminal && s.EnvTo != SecretEnvTerminal {
			continue
		}
		env = append(env, s.Env+"="+s.Value)
		if s.Login {
			env = append(env, s.Env+"_USERNAME="+s.Username)
		}
	}
	return env
}

// --- for Claude ---

// ownerSecrets returns the secrets of the session a terminal pane is in.
func (a *App) ownerSecrets(owner string) (string, []SessionSecret, error) {
	if a.SessionOf == nil {
		return "", nil, nil
	}
	id := a.SessionOf(owner)
	list, err := a.SessionSecrets(id)
	return id, list, err
}

// listSecrets describes them without their values.
func (a *App) listSecrets(owner string) (string, error) {
	_, list, err := a.ownerSecrets(owner)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "This session has no secrets. The user can add them in Tiramisu: right-click the session in the sidebar, Secrets.", nil
	}
	var b strings.Builder
	b.WriteString("The secrets of this session. You can use them, not see them:")
	for _, s := range list {
		kind := "key"
		if s.Login {
			kind = fmt.Sprintf("password for username %q", s.Username)
		}
		site := s.Site
		if s.Site == "" {
			site = "this computer (localhost)"
		}
		fmt.Fprintf(&b, "\n- %q: %s; on web pages, only for %s", s.Name, kind, site)
		switch s.EnvTo {
		case SecretEnvStage:
			fmt.Fprintf(&b, "; in $%s for the app on the stage", s.Env)
		case SecretEnvTerminal:
			fmt.Fprintf(&b, "; in $%s for the app on the stage and in terminals", s.Env)
		}
	}
	return b.String(), nil
}

// fillSecrets puts the values into the steps that name one. It reports whether
// there are any.
func (a *App) fillSecrets(owner string, steps []stage.Step) (bool, error) {
	any := false
	for i := range steps {
		st := &steps[i]
		if st.Secret == "" {
			continue
		}
		if st.Action != "type" || st.Text != "" {
			return false, fmt.Errorf("step %d: secret goes with the action type, instead of text", i+1)
		}
		_, list, err := a.ownerSecrets(owner)
		if err != nil {
			return false, err
		}
		at := slices.IndexFunc(list, func(s SessionSecret) bool { return strings.EqualFold(s.Name, st.Secret) })
		if at < 0 {
			return false, fmt.Errorf("step %d: there is no secret %q; stage_secrets lists them", i+1, st.Secret)
		}
		st.Text = list[at].Value
		st.Private = &stage.Private{Site: list[at].Site, Password: list[at].Login}
		any = true
	}
	return any, nil
}

// hideSecrets replaces values that turn up in what Claude gets to read, such as
// a log or a field's contents. Short ones would turn up by chance.
func (a *App) hideSecrets(owner, text string) string {
	_, list, _ := a.ownerSecrets(owner)
	slices.SortFunc(list, func(x, y SessionSecret) int { return len(y.Value) - len(x.Value) })
	for _, s := range list {
		if len(s.Value) < 5 {
			continue
		}
		for _, v := range []string{s.Value, inJSON(s.Value, false), inJSON(s.Value, true), url.QueryEscape(s.Value), url.PathEscape(s.Value)} {
			text = strings.ReplaceAll(text, v, "[secret "+s.Name+"]")
		}
	}
	return text
}

// inJSON returns how a value looks within a JSON string; some writers, Go's
// among them, also escape what is special in HTML.
func inJSON(v string, html bool) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(html)
	_ = enc.Encode(v)
	s := strings.TrimSuffix(b.String(), "\n")
	return s[1 : len(s)-1]
}

// KeepSecretsInMemory makes this App leave the user's keyring alone, for tests.
func (a *App) KeepSecretsInMemory() { a.secrets.vault = memoryVault{} }

type memoryVault map[string][]byte

func (m memoryVault) load(session string) ([]byte, error)    { return m[session], nil }
func (m memoryVault) save(session string, data []byte) error { m[session] = data; return nil }
func (m memoryVault) remove(session string) error            { delete(m, session); return nil }

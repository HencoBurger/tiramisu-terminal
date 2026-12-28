package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type Profile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	HomeDir string `json:"homeDir"`
}

type TabConfig struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	WorkDir       string `json:"workDir"`
	SessionID     string `json:"sessionId"`
	SoundOverride string `json:"soundOverride"`
	ProfileID     string `json:"profileId"`
	Model         string `json:"model"`
	Provider      string `json:"provider,omitempty"`
	WorkerModel   string `json:"workerModel,omitempty"`
	VisionModel   string `json:"visionModel,omitempty"`
	ImageModel    string `json:"imageModel,omitempty"`
	VideoModel    string `json:"videoModel,omitempty"`
	Effort        string `json:"effort,omitempty"`
	ShellProfile  string `json:"shellProfile,omitempty"`
	// Terminal tabs: the command that reopens the Claude CLI session that was
	// running in the tab when it was last saved ("" when none was).
	ResumeCommand string `json:"resumeCommand,omitempty"`
	Type          string `json:"type"`
	// Stopped tabs keep their place in the tab bar but run no process until
	// started again.
	Stopped bool `json:"stopped,omitempty"`
	// IDE tabs: the open file paths and which one was active, for restore.
	OpenFiles  []string `json:"openFiles,omitempty"`
	ActiveFile string   `json:"activeFile,omitempty"`
}

// AppConfig is kept for backward compatibility during migration.
type AppConfig struct {
	DefaultSound   string      `json:"defaultSound"`
	Theme          string      `json:"theme"`
	PermissionMode string      `json:"permissionMode"`
	ProjectName    string      `json:"projectName"`
	Tabs           []TabConfig `json:"tabs"`
	Profiles       []Profile   `json:"profiles"`
}

// GlobalConfig holds shared defaults across all windows.
type GlobalConfig struct {
	DefaultSound   string    `json:"defaultSound"`
	Theme          string    `json:"theme"`
	PermissionMode string    `json:"permissionMode"`
	Profiles       []Profile `json:"profiles"`
	// Provider settings for the native chat runtime. The OpenRouter API key is NOT
	// here — it lives in secrets.json (see secrets.go).
	OllamaBaseURL    string            `json:"ollamaBaseURL"`
	EnabledProviders []string          `json:"enabledProviders"`
	DefaultModels    map[string]string `json:"defaultModels"`
	// Suppress reasoning-model "thinking" (sends reasoning_effort:none to Ollama) —
	// gives direct answers and avoids verbose reasoning overflowing the context.
	DisableThinking bool `json:"disableThinking"`
	// Extra instructions appended to the native agent's system prompt (editable preprompt).
	CustomInstructions string `json:"customInstructions"`
	// Token budget at which the native runtime auto-summarizes older turns (0 = default).
	ContextBudgetTokens int `json:"contextBudgetTokens"`
	// Max characters of a single tool result kept in context (0 = default). Large
	// outputs (e.g. curl of a web page) are truncated so they can't blow the context.
	MaxToolOutputChars int `json:"maxToolOutputChars"`
	// Max model→tools rounds per native agent run before the harness asks the
	// model to wrap up (0 = default).
	MaxAgentRounds int `json:"maxAgentRounds"`
	// Keybindings overrides app-level shortcuts per action name (e.g.
	// "close-tab": "ctrl+shift+w"); absent actions use the built-in default.
	Keybindings map[string]string `json:"keybindings,omitempty"`
	// ShellProfiles are the named commands offered when opening a terminal
	// tab (distinct from Profiles, which are Claude HOME environments).
	ShellProfiles []ShellProfile `json:"shellProfiles,omitempty"`
	// Negative flags so the zero value keeps both features enabled.
	DisablePasteWarning bool `json:"disablePasteWarning,omitempty"`
	DisableTermNotify   bool `json:"disableTermNotify,omitempty"`
	// TrustedProjectTools maps canonical workdir → sha256 of the approved
	// .tiramisu toolset (manifests + scripts + instructions.md). App-level on
	// purpose: trust must never travel inside the repo it vouches for.
	TrustedProjectTools map[string]string `json:"trustedProjectTools,omitempty"`
	// PlainChatText renders chat prose as selectable plain text by default
	// (Fyne's styled RichText cannot be selected); the per-message toggle
	// then flips into the styled view instead.
	PlainChatText bool `json:"plainChatText,omitempty"`
	// DisableInputHistory stops recording what the user enters (see
	// inputhistory.go).
	DisableInputHistory bool `json:"disableInputHistory,omitempty"`
	// StageChecks are the projects in which Claude is reminded to test its
	// changes on a stage (see stagecheck.go), by canonical folder.
	StageChecks map[string]bool `json:"stageChecks,omitempty"`
}

// ShellProfile is a named terminal command, e.g. {"fish", "fish"} or
// {"py", "python3"}. Command is split shell-words style (quotes honored,
// no operators/expansion — it is exec'd, not run through a shell).
type ShellProfile struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

// WindowSession holds per-window state.
type WindowSession struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Tabs             []TabConfig `json:"tabs"`
	DefaultWorkDir   string      `json:"defaultWorkDir,omitempty"`
	ThemeOverride    string      `json:"themeOverride,omitempty"`
	SoundOverride    string      `json:"soundOverride,omitempty"`
	PermModeOverride string      `json:"permModeOverride,omitempty"`
	// Color is the session's colour code in the sidebar: a palette name (see
	// the UI's sessionColors), "none", or "" to derive it from the name.
	Color        string `json:"color,omitempty"`
	CreatedAt    int64  `json:"createdAt"`
	LastOpenedAt int64  `json:"lastOpenedAt"`
}

// WindowSessionSummary is returned by ListWindowSessions.
type WindowSessionSummary struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	TabCount     int    `json:"tabCount"`
	LastOpenedAt int64  `json:"lastOpenedAt"`
	Color        string `json:"color,omitempty"`
}

// EffectiveConfig merges global defaults with session overrides.
type EffectiveConfig struct {
	Theme          string    `json:"theme"`
	DefaultSound   string    `json:"defaultSound"`
	PermissionMode string    `json:"permissionMode"`
	Profiles       []Profile `json:"profiles"`
}

type App struct {
	ctx context.Context
	// Bus carries all domain→UI events (an exported field, not a method, so
	// Wails' binding generator ignores it). UI hosts subscribe to it.
	Bus *Bus
	// OpenDirDialog is the host UI's directory picker, injected by each entry
	// point (Wails runtime dialog / Fyne dialog). May be nil in headless use.
	OpenDirDialog func() (string, error)
	// SessionOf returns the id of the window session a terminal pane is in, or
	// "". The host UI sets it; it is called from any goroutine.
	SessionOf func(owner string) string

	secrets sessionSecrets

	sessions         map[string]*ClaudeSession
	sessMu           sync.RWMutex
	agentSessions    map[string]*AgentSession
	agentMu          sync.RWMutex
	pendingPerms     map[string]chan bool
	permMu           sync.Mutex
	pendingAsks      map[string]chan string
	askMu            sync.Mutex
	terminals        map[string]*PTYSession
	termMu           sync.RWMutex
	stages           stageHost // see stage.go
	checks           stageChecks
	links            claudeLinks
	globalConfig     GlobalConfig
	globalConfigPath string
	// configMu guards globalConfig writes from agent goroutines (the trust
	// helpers in projecttools.go — UI writes stay on the UI thread).
	configMu sync.Mutex
	// declinedToolsets remembers denied project-tool trust prompts for this
	// app run (key: canonicalWorkDir+"\x00"+hash) so a denial doesn't
	// re-prompt on every message.
	declinedToolsets map[string]bool
	declinedMu       sync.Mutex
	windowSession    *WindowSession
	closing          bool
	closingMu        sync.RWMutex
	watcher          *fileWatcher
	watcherMu        sync.Mutex
	// pluginMu serializes the one-time editor plugin bootstrap so two editor
	// tabs opening at once don't race the clone (see EnsureEditorPlugins).
	pluginMu sync.Mutex
	// Cache of per-model metadata (key "provider/model"), fetched lazily from
	// each provider's model list at most once per app run.
	modelCtxLens    map[string]int
	modelImgIn      map[string]bool
	modelCtxFetched map[string]bool
	modelCtxMu      sync.Mutex
}

func NewApp() *App {
	return &App{
		Bus:             NewBus(),
		sessions:        make(map[string]*ClaudeSession),
		agentSessions:   make(map[string]*AgentSession),
		pendingPerms:    make(map[string]chan bool),
		pendingAsks:     make(map[string]chan string),
		terminals:       make(map[string]*PTYSession),
		modelCtxLens:    make(map[string]int),
		modelImgIn:      make(map[string]bool),
		modelCtxFetched: make(map[string]bool),
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	// Before any tab process exists: see scope_linux.go.
	isolateSelf()
	a.loadGlobalConfig()
	a.migrateOldConfig()
	a.cleanupOrphanScrollback()
	go a.CopyClaudeHistory() // see inputhistory.go
}

// Startup and Shutdown expose the lifecycle hooks as package functions rather
// than methods so UI hosts can call them without Wails binding them to the
// frontend (Bind reflects every exported method on App).
func Startup(a *App, ctx context.Context) { a.startup(ctx) }
func Shutdown(a *App)                     { a.shutdown(context.Background()) }

// cleanupOrphanScrollback removes persisted terminal scrollback files for tabs
// that are no longer referenced by any saved window session. This reclaims disk
// for tabs the user permanently closed, while keeping files for tabs that simply
// survived an app quit.
func (a *App) cleanupOrphanScrollback() {
	scrollDir, err := a.scrollbackDir()
	if err != nil {
		return
	}
	scrollEntries, err := os.ReadDir(scrollDir)
	if err != nil {
		return
	}

	// Collect every tab ID referenced across all session files.
	referenced := make(map[string]bool)
	if sessDir, err := a.sessionsDir(); err == nil {
		if sessEntries, err := os.ReadDir(sessDir); err == nil {
			for _, entry := range sessEntries {
				if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
					continue
				}
				data, err := os.ReadFile(filepath.Join(sessDir, entry.Name()))
				if err != nil {
					continue
				}
				var ws WindowSession
				if err := json.Unmarshal(data, &ws); err != nil {
					continue
				}
				for _, tab := range ws.Tabs {
					referenced[tab.ID] = true
				}
			}
		}
	}

	for _, entry := range scrollEntries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".ansi" {
			continue
		}
		tabID := strings.TrimSuffix(entry.Name(), ".ansi")
		if !referenced[tabID] {
			_ = os.Remove(filepath.Join(scrollDir, entry.Name()))
		}
	}
}

// WatchEditorFiles registers the set of files an editor tab currently has open
// so the backend can notify the frontend ("editor:file-changed") when any of
// them changes on disk — e.g. edited by a Claude session or an external tool.
// The frontend calls this whenever a tab's open-file set changes; passing an
// empty slice (or on tab close) stops watching that tab's files.
func (a *App) WatchEditorFiles(tabID string, paths []string) error {
	a.watcherMu.Lock()
	if a.watcher == nil {
		w, err := newFileWatcher(func(path string) {
			a.safeEmit("editor:file-changed", path)
		})
		if err != nil {
			a.watcherMu.Unlock()
			return err
		}
		a.watcher = w
	}
	w := a.watcher
	a.watcherMu.Unlock()

	w.setTab(tabID, paths)
	return nil
}

func (a *App) safeEmit(eventName string, data ...interface{}) {
	a.closingMu.RLock()
	defer a.closingMu.RUnlock()
	if a.closing {
		return
	}
	a.Bus.Emit(eventName, data...)
}

func (a *App) shutdown(ctx context.Context) {
	a.closingMu.Lock()
	a.closing = true
	a.closingMu.Unlock()

	a.sessMu.Lock()
	sessions := make([]*ClaudeSession, 0, len(a.sessions))
	for _, s := range a.sessions {
		sessions = append(sessions, s)
	}
	a.sessions = make(map[string]*ClaudeSession)
	a.sessMu.Unlock()

	for _, s := range sessions {
		a.stopSession(s)
	}

	a.agentMu.Lock()
	agents := make([]*AgentSession, 0, len(a.agentSessions))
	for _, s := range a.agentSessions {
		agents = append(agents, s)
	}
	a.agentSessions = make(map[string]*AgentSession)
	a.agentMu.Unlock()

	for _, s := range agents {
		a.stopAgent(s)
	}

	a.termMu.Lock()
	terminals := make([]*PTYSession, 0, len(a.terminals))
	for _, t := range a.terminals {
		terminals = append(terminals, t)
	}
	a.terminals = make(map[string]*PTYSession)
	a.termMu.Unlock()

	for _, t := range terminals {
		if err := a.closePTY(t); err != nil {
			log.Printf("error closing terminal %s: %v", t.id, err)
		}
	}

	a.closeStages()

	a.watcherMu.Lock()
	if a.watcher != nil {
		a.watcher.close()
		a.watcher = nil
	}
	a.watcherMu.Unlock()

	if a.windowSession != nil {
		_ = a.saveWindowSessionFile(a.windowSession)
	}
	_ = a.saveGlobalConfigFile()
}

func (a *App) configDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".tiramisu")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	return dir, nil
}

func (a *App) sessionsDir() (string, error) {
	cfgDir, err := a.configDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cfgDir, "sessions")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	return dir, nil
}

func (a *App) loadGlobalConfig() {
	dir, err := a.configDir()
	if err != nil {
		return
	}
	a.globalConfigPath = filepath.Join(dir, "config.json")
	data, err := os.ReadFile(a.globalConfigPath)
	if err != nil {
		a.globalConfig = GlobalConfig{
			DefaultSound:  "ding",
			Theme:         "dark",
			OllamaBaseURL: defaultOllamaBaseURL,
		}
		return
	}
	_ = json.Unmarshal(data, &a.globalConfig)
	if a.globalConfig.DefaultSound == "" {
		a.globalConfig.DefaultSound = "ding"
	}
	if a.globalConfig.Theme == "" {
		a.globalConfig.Theme = "dark"
	}
	if a.globalConfig.OllamaBaseURL == "" {
		a.globalConfig.OllamaBaseURL = defaultOllamaBaseURL
	}
	// Migration: 6000 was the old forced default that the settings UI wrote on
	// every save — nobody chose it deliberately. Treat it as "auto" (0) so the
	// per-model budget from the provider's context_length can kick in.
	if a.globalConfig.ContextBudgetTokens == 6000 {
		a.globalConfig.ContextBudgetTokens = 0
	}
}

func (a *App) saveGlobalConfigFile() error {
	if a.globalConfigPath == "" {
		dir, err := a.configDir()
		if err != nil {
			return err
		}
		a.globalConfigPath = filepath.Join(dir, "config.json")
	}
	data, err := json.MarshalIndent(a.globalConfig, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.globalConfigPath, data, 0644)
}

// migrateOldConfig migrates old AppConfig (with tabs/projectName) to the new format.
func (a *App) migrateOldConfig() {
	if a.globalConfigPath == "" {
		return
	}
	data, err := os.ReadFile(a.globalConfigPath)
	if err != nil {
		return
	}
	var old AppConfig
	if err := json.Unmarshal(data, &old); err != nil {
		return
	}
	if len(old.Tabs) == 0 {
		return
	}

	// Create a session from the old tabs
	now := time.Now().Unix()
	name := old.ProjectName
	if name == "" {
		name = "Migrated Session"
	}
	ws := &WindowSession{
		ID:           uuid.New().String(),
		Name:         name,
		Tabs:         old.Tabs,
		CreatedAt:    now,
		LastOpenedAt: now,
	}
	if err := a.saveWindowSessionFile(ws); err != nil {
		log.Printf("migration: failed to save session: %v", err)
		return
	}

	// Copy global fields from old config
	a.globalConfig = GlobalConfig{
		DefaultSound:   old.DefaultSound,
		Theme:          old.Theme,
		PermissionMode: old.PermissionMode,
		Profiles:       old.Profiles,
	}
	if a.globalConfig.DefaultSound == "" {
		a.globalConfig.DefaultSound = "ding"
	}
	if a.globalConfig.Theme == "" {
		a.globalConfig.Theme = "dark"
	}
	_ = a.saveGlobalConfigFile()
	log.Printf("migration: migrated %d tabs to session %q (%s)", len(old.Tabs), name, ws.ID)
}

func (a *App) saveWindowSessionFile(ws *WindowSession) error {
	dir, err := a.sessionsDir()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(ws, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ws.ID+".json"), data, 0644)
}

// --- Exported methods (the domain API the UI layer calls) ---

func (a *App) GetGlobalConfig() GlobalConfig {
	return a.globalConfig
}

func (a *App) SaveGlobalConfig(config GlobalConfig) error {
	a.globalConfig = config
	return a.saveGlobalConfigFile()
}

func (a *App) ListWindowSessions() ([]WindowSessionSummary, error) {
	sessions, err := a.WindowSessions()
	if err != nil {
		return nil, err
	}
	var summaries []WindowSessionSummary
	for _, ws := range sessions {
		summaries = append(summaries, WindowSessionSummary{
			ID:           ws.ID,
			Name:         ws.Name,
			TabCount:     len(ws.Tabs),
			LastOpenedAt: ws.LastOpenedAt,
			Color:        ws.Color,
		})
	}
	return summaries, nil
}

// WindowSessions reads all saved sessions, the last opened first.
func (a *App) WindowSessions() ([]WindowSession, error) {
	dir, err := a.sessionsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var sessions []WindowSession
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var ws WindowSession
		if err := json.Unmarshal(data, &ws); err != nil {
			continue
		}
		sessions = append(sessions, ws)
	}

	sort.Slice(sessions, func(i, j int) bool {
		return sessions[i].LastOpenedAt > sessions[j].LastOpenedAt
	})

	return sessions, nil
}

// CreateWindowSession makes and persists a new window session. workDir (may
// be empty) becomes its default work dir — the folder new tabs open in.
func (a *App) CreateWindowSession(name, workDir string) (WindowSession, error) {
	ws, err := a.AddWindowSession(name, workDir)
	if err != nil {
		return WindowSession{}, err
	}
	a.windowSession = &ws
	a.safeEmit("window:set-title", name)
	return ws, nil
}

// AddWindowSession is CreateWindowSession for a session that isn't put on
// screen, with these tabs in it.
func (a *App) AddWindowSession(name, workDir string, tabs ...TabConfig) (WindowSession, error) {
	now := time.Now().Unix()
	ws := WindowSession{
		ID:             uuid.New().String(),
		Name:           name,
		DefaultWorkDir: workDir,
		Tabs:           append([]TabConfig{}, tabs...),
		CreatedAt:      now,
		LastOpenedAt:   now,
	}
	if err := a.saveWindowSessionFile(&ws); err != nil {
		return WindowSession{}, err
	}
	return ws, nil
}

// ConfigDir is the folder the app keeps its files in.
func (a *App) ConfigDir() (string, error) { return a.configDir() }

func (a *App) LoadWindowSession(id string) (WindowSession, error) {
	dir, err := a.sessionsDir()
	if err != nil {
		return WindowSession{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return WindowSession{}, err
	}
	var ws WindowSession
	if err := json.Unmarshal(data, &ws); err != nil {
		return WindowSession{}, err
	}
	ws.LastOpenedAt = time.Now().Unix()
	if err := a.saveWindowSessionFile(&ws); err != nil {
		return WindowSession{}, err
	}
	a.windowSession = &ws
	a.safeEmit("window:set-title", ws.Name)
	return ws, nil
}

func (a *App) SaveWindowSession(session WindowSession) error {
	a.windowSession = &session
	return a.saveWindowSessionFile(&session)
}

// SaveWindowSessionFile writes a session without making it the current one —
// for a window that keeps several sessions running.
func (a *App) SaveWindowSessionFile(session WindowSession) error {
	return a.saveWindowSessionFile(&session)
}

// SetCurrentWindowSession names the session on screen (nil for none). Its
// overrides are the ones GetEffectiveConfig applies. The pointer is kept, so
// later edits to the session's overrides take effect without another call.
func (a *App) SetCurrentWindowSession(session *WindowSession) {
	a.windowSession = session
}

// RenameWindowSession updates a saved session's name in place, without the
// load side effects (current-session pointer, last-opened bump, title event).
func (a *App) RenameWindowSession(id, name string) error {
	dir, err := a.sessionsDir()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return err
	}
	var ws WindowSession
	if err := json.Unmarshal(data, &ws); err != nil {
		return err
	}
	ws.Name = name
	return a.saveWindowSessionFile(&ws)
}

// SetWindowSessionColor updates a saved session's colour code in place, like
// RenameWindowSession.
func (a *App) SetWindowSessionColor(id, color string) error {
	dir, err := a.sessionsDir()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		return err
	}
	var ws WindowSession
	if err := json.Unmarshal(data, &ws); err != nil {
		return err
	}
	ws.Color = color
	return a.saveWindowSessionFile(&ws)
}

func (a *App) DeleteWindowSession(id string) error {
	dir, err := a.sessionsDir()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, id+".json")); err != nil {
		return err
	}
	if err := a.SetSessionSecrets(id, nil); err != nil && !errors.Is(err, errNoKeyring) {
		return fmt.Errorf("the session is deleted, but its secrets are still in your keyring: %w", err)
	}
	return nil
}

func (a *App) GetEffectiveConfig() EffectiveConfig {
	ec := EffectiveConfig{
		Theme:          a.globalConfig.Theme,
		DefaultSound:   a.globalConfig.DefaultSound,
		PermissionMode: a.globalConfig.PermissionMode,
		Profiles:       a.globalConfig.Profiles,
	}
	if a.windowSession != nil {
		if a.windowSession.ThemeOverride != "" {
			ec.Theme = a.windowSession.ThemeOverride
		}
		if a.windowSession.SoundOverride != "" {
			ec.DefaultSound = a.windowSession.SoundOverride
		}
		if a.windowSession.PermModeOverride != "" {
			ec.PermissionMode = a.windowSession.PermModeOverride
		}
	}
	return ec
}

func (a *App) effectivePermissionMode() string {
	if a.windowSession != nil && a.windowSession.PermModeOverride != "" {
		return a.windowSession.PermModeOverride
	}
	return a.globalConfig.PermissionMode
}

func (a *App) OpenDirectoryDialog() (string, error) {
	if a.OpenDirDialog == nil {
		return "", nil
	}
	return a.OpenDirDialog()
}

func (a *App) SetWindowTitle(title string) {
	a.safeEmit("window:set-title", title)
}

func (a *App) GetHomeDir() (string, error) {
	return os.UserHomeDir()
}

func (a *App) NewWindow() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Start()
}

func (a *App) Log(msg string) {
	log.Println(msg)
}

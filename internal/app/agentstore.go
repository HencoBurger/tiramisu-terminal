package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Native (Ollama/OpenRouter) conversations are persisted per tab as JSON under
// ~/.tiramisu/sessions/agent/<tabID>.json so they survive app restarts. Claude
// sessions are persisted by the claude CLI itself; this is the native analogue.

func (a *App) agentHistoryPath(tabID string) (string, error) {
	if tabID == "" || strings.ContainsAny(tabID, "/\\") || strings.Contains(tabID, "..") {
		return "", fmt.Errorf("invalid tab id %q", tabID)
	}
	dir, err := a.sessionsDir()
	if err != nil {
		return "", err
	}
	agentDir := filepath.Join(dir, "agent")
	if err := os.MkdirAll(agentDir, 0755); err != nil {
		return "", err
	}
	return filepath.Join(agentDir, tabID+".json"), nil
}

func (a *App) saveAgentHistory(tabID string, history []ChatTurn) {
	path, err := a.agentHistoryPath(tabID)
	if err != nil {
		return
	}
	data, err := json.Marshal(history)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0644)
}

func (a *App) loadAgentHistory(tabID string) ([]ChatTurn, error) {
	path, err := a.agentHistoryPath(tabID)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var h []ChatTurn
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, err
	}
	return h, nil
}

// DeleteAgentHistory removes a tab's persisted native conversation (bound).
func (a *App) DeleteAgentHistory(tabID string) error {
	path, err := a.agentHistoryPath(tabID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// LoadAgentSessionHistory returns a tab's persisted native conversation as renderable
// HistoryMessages (reusing the Claude history shape so the frontend renders both).
func (a *App) LoadAgentSessionHistory(tabID string) ([]HistoryMessage, error) {
	history, err := a.loadAgentHistory(tabID)
	if err != nil || len(history) == 0 {
		return nil, err
	}
	var out []HistoryMessage
	toolByID := map[string]*HistoryTool{}
	toolMsg := map[string]*HistoryMessage{}
	for _, turn := range history {
		switch turn.Role {
		case "user":
			out = append(out, HistoryMessage{Role: "user", Content: turn.Content, Images: turn.Images})
		case "assistant":
			msg := HistoryMessage{Role: "assistant", Content: turn.Content}
			for _, tc := range turn.ToolCalls {
				msg.Tools = append(msg.Tools, HistoryTool{ID: tc.ID, Name: tc.Function.Name, Input: tc.Function.Arguments})
			}
			out = append(out, msg)
			last := &out[len(out)-1]
			for i := range last.Tools {
				toolByID[last.Tools[i].ID] = &last.Tools[i]
				toolMsg[last.Tools[i].ID] = last
			}
		case "tool":
			if ht, ok := toolByID[turn.ToolCallID]; ok {
				ht.Output = turn.Content
				// Generated media lives only in the tool-result text; recover
				// the file paths so restored chats show the images/videos.
				if msg := toolMsg[turn.ToolCallID]; msg != nil {
					switch ht.Name {
					case "generate_image":
						msg.Images = append(msg.Images, extractSavedPaths(turn.Content, "Image saved to ")...)
					case "generate_video":
						msg.Videos = append(msg.Videos, extractSavedPaths(turn.Content, "Video saved to ")...)
					}
				}
			}
		}
	}
	return out, nil
}

// extractSavedPaths parses "<prefix><p1>, <p2> and …" tool results back into
// file paths, keeping only files that still exist on disk.
func extractSavedPaths(output, prefix string) []string {
	rest, ok := strings.CutPrefix(output, prefix)
	if !ok {
		return nil
	}
	if i := strings.Index(rest, " and "); i >= 0 {
		rest = rest[:i]
	}
	var paths []string
	for _, p := range strings.Split(rest, ", ") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			paths = append(paths, p)
		}
	}
	return paths
}

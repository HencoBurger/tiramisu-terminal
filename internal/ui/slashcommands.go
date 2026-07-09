package ui

// slashCommand mirrors frontend/src/types/slashCommands.ts.
type slashCommand struct {
	Name        string
	Description string
	Action      string
}

var slashCommands = []slashCommand{
	{"/clear", "Clear chat messages", "clear"},
	{"/stop", "Stop the current session", "stop"},
	{"/new", "Open a new tab", "new"},
	{"/rename", "Rename current tab", "rename"},
	{"/workdir", "Change working directory", "workdir"},
	{"/sessions", "Browse saved sessions", "sessions"},
	{"/settings", "Open settings panel", "settings"},
	{"/debug", "Toggle debug log", "debug"},
	{"/plan", "Toggle plan mode", "plan"},
	{"/brainstorm", "Toggle brainstorm mode", "brainstorm"},
	{"/compact", "Compact conversation into summary", "compact"},
	{"/tools", "List project tools from .tiramisu", "tools"},
	{"/skills", "List available skills", "skills"},
	{"/diff", "Show git diff for working directory", "diff"},
	{"/model", "Switch model", "model"},
	{"/help", "Show all available commands", "help"},
	{"/status", "Show current session status", "status"},
}

func matchingCommands(prefix string) []slashCommand {
	var out []slashCommand
	for _, cmd := range slashCommands {
		if len(prefix) <= len(cmd.Name) && cmd.Name[:len(prefix)] == prefix {
			out = append(out, cmd)
		}
	}
	return out
}

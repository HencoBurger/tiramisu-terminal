package main

import (
	"context"
	"fmt"
	"strings"
)

const (
	defaultContextBudgetTokens = 6000
	// maxSummaryInputChars bounds the text handed to the summarizer model so a
	// large budget (big-context models) can't overflow the worker's own context.
	maxSummaryInputChars = 48000
	// Mid-run pruning: keep this many most-recent tool results verbatim and only
	// clear bodies that are actually worth reclaiming.
	keepRecentToolResults = 4
	minPrunableToolChars  = 500
)

// contextBudget returns the token budget for a session's history: the explicit
// user setting when configured, else ~60% of the model's reported context window
// (leaving headroom for the reply and estimate error), else a conservative
// default suited to a stock Ollama setup.
func (a *App) contextBudget(session *AgentSession) int {
	if b := a.globalConfig.ContextBudgetTokens; b > 0 {
		return b
	}
	if n := a.modelContextLength(session.Provider, session.Model); n > 0 {
		return n * 6 / 10
	}
	return defaultContextBudgetTokens
}

// emitUsage publishes the tab's context meter: provider-reported tokens when the
// last turn carried usage, chars/4 estimate otherwise, against the budget.
func (a *App) emitUsage(session *AgentSession) {
	budget := a.contextBudget(session)
	session.mu.Lock()
	used := session.lastUsage
	if used == 0 {
		used = estTokens(session.history)
	}
	session.mu.Unlock()
	a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "usage", UsedTokens: used, BudgetTokens: budget})
}

// estTokens roughly estimates a history's token footprint: text ≈ chars/4, images
// counted flat (they tokenize to a fixed-ish cost regardless of base64 length).
func estTokens(history []ChatTurn) int {
	chars := 0
	images := 0
	for _, t := range history {
		chars += len(t.Content)
		for _, tc := range t.ToolCalls {
			chars += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
		images += len(t.Images)
	}
	return chars/4 + images*1200
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…[truncated]"
}

// renderForSummary turns turns into bounded plain text (images dropped, big content
// truncated) so summarizing them doesn't itself overflow the worker's context.
func renderForSummary(turns []ChatTurn) string {
	var b strings.Builder
	for _, t := range turns {
		content := clip(t.Content, 1500)
		if len(t.Images) > 0 {
			content += fmt.Sprintf(" [%d image(s) omitted]", len(t.Images))
		}
		for _, tc := range t.ToolCalls {
			content += fmt.Sprintf(" [called %s(%s)]", tc.Function.Name, clip(tc.Function.Arguments, 200))
		}
		if strings.TrimSpace(content) == "" {
			continue
		}
		b.WriteString(t.Role)
		b.WriteString(": ")
		b.WriteString(content)
		b.WriteString("\n")
	}
	return b.String()
}

const compactSummaryPrompt = `Summarize the following conversation so another agent can continue the task with no loss of essential information. Capture: the user's goal/task, files inspected and key facts/contents about them, decisions and changes made so far, and the current state / next step. Be concise but keep concrete technical details (file names, function names, specifics) needed to continue. Output only the summary.

CONVERSATION:
`

// maybeCompact summarizes older turns when the history exceeds the context budget,
// replacing them with one summary while keeping the system prompt and the latest user
// exchange verbatim. Best-effort: on any failure it leaves history unchanged.
func (a *App) maybeCompact(ctx context.Context, session *AgentSession) {
	budget := a.contextBudget(session)

	session.mu.Lock()
	history := append([]ChatTurn{}, session.history...)
	lastUsage := session.lastUsage
	session.mu.Unlock()

	// Trigger on the chars/4 estimate OR the provider-reported usage of the last
	// turn — the latter catches tokenizer-dense content the estimate undercounts.
	if (estTokens(history) <= budget && lastUsage <= budget) || len(history) < 3 {
		return
	}

	// Clean boundary: summarize everything between the system prompt and the last
	// user turn; keep the system prompt, the summary, and the last user exchange.
	lastUser := -1
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" {
			lastUser = i
			break
		}
	}
	if lastUser <= 1 {
		return // nothing older than the current turn to summarize (single big turn)
	}

	systemTurn := history[0]
	toSummarize := history[1:lastUser]
	keep := history[lastUser:]

	prov, err := a.providerFor(session.Provider)
	if err != nil {
		return
	}
	model := session.WorkerModel
	if model == "" {
		model = session.Model
	}

	a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "notice", Text: "Context window filling up — summarizing earlier conversation…"})
	a.emitActivity(session.TabID, fmt.Sprintf("compacting conversation (%s)…", model))

	rendered := clip(renderForSummary(toSummarize), min(budget*4, maxSummaryInputChars)) // keep the summary input bounded
	msgs := []ChatTurn{{Role: "user", Content: compactSummaryPrompt + rendered}}
	res, serr := prov.StreamChat(ctx, model, msgs, nil, "", StreamCallbacks{})
	if serr != nil {
		return
	}
	a.recordUsage(session, msgs, res)
	summary := res.Content
	if strings.TrimSpace(summary) == "" {
		summary = res.Reasoning
	}
	if strings.TrimSpace(summary) == "" {
		return
	}

	newHistory := []ChatTurn{
		systemTurn,
		{Role: "user", Content: "[Summary of earlier conversation]\n" + strings.TrimSpace(summary)},
	}
	newHistory = append(newHistory, keep...)

	session.mu.Lock()
	session.history = newHistory
	session.lastUsage = 0 // stale after rewriting history; next turn re-measures
	session.mu.Unlock()
	a.persistAgentHistory(session)

	a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "notice", Text: "Earlier conversation summarized to free up context."})
	a.emitUsage(session)
}

// maybePruneToolResults frees context mid-run by clearing the bodies of older
// tool results once the history exceeds the budget. Unlike maybeCompact it makes
// no model call and preserves message structure (assistant tool_calls keep their
// paired tool turns), so it's safe between tool iterations; full summarization
// still happens at the next user turn. The most recent keepRecentToolResults
// results are kept verbatim since the model likely still needs them.
func (a *App) maybePruneToolResults(session *AgentSession, emit bool) {
	budget := a.contextBudget(session)

	session.mu.Lock()
	if estTokens(session.history) <= budget && session.lastUsage <= budget {
		session.mu.Unlock()
		return
	}
	recent := 0
	changed := false
	for i := len(session.history) - 1; i >= 0; i-- {
		t := &session.history[i]
		if t.Role != "tool" {
			continue
		}
		recent++
		if recent <= keepRecentToolResults || len(t.Content) <= minPrunableToolChars ||
			strings.HasPrefix(t.Content, "[tool result cleared") {
			continue
		}
		t.Content = fmt.Sprintf("[tool result cleared (%d chars) to free context — re-run the tool if you still need it]", len(t.Content))
		changed = true
	}
	if changed {
		session.lastUsage = 0 // stale after pruning; next turn re-measures
	}
	session.mu.Unlock()

	if changed && emit {
		a.safeEmit("agent:event", session.TabID, AgentEvent{Type: "notice", Text: "Context filling up — cleared older tool results."})
		a.emitUsage(session)
	}
}

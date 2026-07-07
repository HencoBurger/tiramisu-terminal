package app

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// ModelInfo is a provider-neutral model descriptor for the picker.
type ModelInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// ContextLength is the model's context window in tokens as reported by the
	// provider's model list (0 = unknown; Ollama's list doesn't report it).
	ContextLength int `json:"contextLength,omitempty"`
	// SupportsImages reports image input support as declared by the provider's
	// model list (only meaningful for OpenRouter; Ollama doesn't report it).
	SupportsImages bool `json:"supportsImages,omitempty"`
	// SupportsReasoning reports whether the model accepts the reasoning/effort
	// parameter (OpenRouter's supported_parameters; unknown for Ollama).
	SupportsReasoning bool `json:"supportsReasoning,omitempty"`
	// OutputsImages / OutputsVideo report generation capability from the
	// provider's output_modalities (OpenRouter only; unknown for Ollama).
	OutputsImages bool `json:"outputsImages,omitempty"`
	OutputsVideo  bool `json:"outputsVideo,omitempty"`
}

// StreamCallbacks receive streaming deltas as a provider response arrives.
type StreamCallbacks struct {
	OnText      func(text string)
	OnReasoning func(text string) // reasoning-model "thinking" deltas
	OnToolStart func(index int, id, name string)
	OnToolArgs  func(index int, argsDelta string)
}

// StreamResult is the assembled outcome of one provider turn.
type StreamResult struct {
	Content   string
	Reasoning string
	ToolCalls []ToolCall
	Finish    string
	// Actual token usage reported by the provider (0 when not reported). The
	// prompt count is the real size of the conversation as tokenized server-side,
	// which is far more accurate than the chars/4 estimate.
	PromptTokens     int
	CompletionTokens int
}

// Provider is the seam every model backend implements. effort ("" = provider
// default) selects the reasoning effort for models that support it.
type Provider interface {
	StreamChat(ctx context.Context, model string, messages []ChatTurn, tools []Tool, effort string, cb StreamCallbacks) (StreamResult, error)
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

const defaultOllamaBaseURL = "http://localhost:11434"

// providerFor resolves a provider by name at request time, pulling config + secrets.
func (a *App) providerFor(name string) (Provider, error) {
	switch name {
	case "ollama":
		base := strings.TrimRight(a.globalConfig.OllamaBaseURL, "/")
		if base == "" {
			base = defaultOllamaBaseURL
		}
		return newOpenAICompat(base+"/v1", "", base+"/api/tags", "ollama", a.globalConfig.DisableThinking), nil
	case "openrouter":
		key := a.resolveProviderKey("openrouter")
		if key == "" {
			return nil, fmt.Errorf("OpenRouter API key not set — add it in Settings")
		}
		return newOpenAICompat("https://openrouter.ai/api/v1", key, "https://openrouter.ai/api/v1/models", "openai", a.globalConfig.DisableThinking), nil
	default:
		return nil, fmt.Errorf("unknown provider %q", name)
	}
}

// ensureModelMeta fetches and caches per-model metadata (context window, image
// support) from the provider's model list. A successful fetch is cached for the
// app's lifetime; failures do NOT latch, so a transient error (offline at
// startup, slow /models response) retries on the next lookup. Caller holds
// a.modelCtxMu.
func (a *App) ensureModelMeta(provider string) {
	if a.modelCtxFetched[provider] {
		return
	}
	prov, err := a.providerFor(provider)
	if err != nil {
		return // e.g. missing API key — retry once it's configured
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	models, lerr := prov.ListModels(ctx)
	cancel()
	if lerr != nil {
		log.Printf("model metadata: fetching %s model list failed (will retry): %v", provider, lerr)
		return
	}
	for _, m := range models {
		if m.ContextLength > 0 {
			a.modelCtxLens[provider+"/"+m.ID] = m.ContextLength
		}
		// Ollama's list carries no modality info — leave those unknown rather
		// than recording a false "no image support" for vision models.
		if provider != "ollama" {
			a.modelImgIn[provider+"/"+m.ID] = m.SupportsImages
		}
	}
	a.modelCtxFetched[provider] = true
}

// modelContextLength returns a model's context window in tokens, or 0 if unknown.
func (a *App) modelContextLength(provider, model string) int {
	a.modelCtxMu.Lock()
	defer a.modelCtxMu.Unlock()
	a.ensureModelMeta(provider)
	return a.modelCtxLens[provider+"/"+model]
}

// modelSupportsImages reports whether a model accepts image input, and whether
// that is actually known (unknown for Ollama and for models missing from the list).
func (a *App) modelSupportsImages(provider, model string) (supported, known bool) {
	a.modelCtxMu.Lock()
	defer a.modelCtxMu.Unlock()
	a.ensureModelMeta(provider)
	v, ok := a.modelImgIn[provider+"/"+model]
	return v, ok
}

// ListProviderModels returns the models offered by a provider (bound to the frontend).
func (a *App) ListProviderModels(provider string) ([]ModelInfo, error) {
	prov, err := a.providerFor(provider)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return prov.ListModels(ctx)
}

// ListProviderGenModels returns a provider's models that can generate the
// given output modality ("image" | "video"). Providers without a filtered
// catalog fall back to the plain model list.
func (a *App) ListProviderGenModels(provider, modality string) ([]ModelInfo, error) {
	prov, err := a.providerFor(provider)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if g, ok := prov.(interface {
		ListGenModels(ctx context.Context, modality string) ([]ModelInfo, error)
	}); ok {
		return g.ListGenModels(ctx, modality)
	}
	return prov.ListModels(ctx)
}

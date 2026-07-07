package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// openAICompat is one OpenAI-compatible client used by BOTH providers. Ollama and
// OpenRouter both speak /v1/chat/completions (SSE), incl. tool calling; they differ
// only in base URL, auth header, and the model-listing endpoint. Stdlib only.
type openAICompat struct {
	chatURL          string
	apiKey           string
	listURL          string
	listKind         string // "ollama" | "openai"
	disableReasoning bool   // send reasoning_effort:none to suppress thinking
	client           *http.Client
}

func newOpenAICompat(base, apiKey, listURL, listKind string, disableReasoning bool) *openAICompat {
	return &openAICompat{
		chatURL:          strings.TrimRight(base, "/") + "/chat/completions",
		apiKey:           apiKey,
		listURL:          listURL,
		listKind:         listKind,
		disableReasoning: disableReasoning,
		client:           &http.Client{},
	}
}

type oaToolDef struct {
	Type     string `json:"type"`
	Function struct {
		Name        string                 `json:"name"`
		Description string                 `json:"description"`
		Parameters  map[string]interface{} `json:"parameters"`
	} `json:"function"`
}

type oaChatRequest struct {
	Model           string                 `json:"model"`
	Messages        []interface{}          `json:"messages"`
	Stream          bool                   `json:"stream"`
	StreamOptions   map[string]interface{} `json:"stream_options,omitempty"` // {"include_usage":true} — providers report token usage in the final chunk
	Tools           []oaToolDef            `json:"tools,omitempty"`
	ReasoningEffort string                 `json:"reasoning_effort,omitempty"` // Ollama: "none" to skip thinking
	Reasoning       interface{}            `json:"reasoning,omitempty"`        // OpenRouter: {exclude:true}
	Modalities      []string               `json:"modalities,omitempty"`       // OpenRouter image output: ["image","text"]
}

// toOAMessage converts a ChatTurn to an OpenAI message. Turns with images become
// multimodal content (an array of text + image_url parts); everything else stays a
// plain string-content message.
func toOAMessage(t ChatTurn) interface{} {
	if len(t.Images) > 0 {
		parts := make([]interface{}, 0, len(t.Images)+1)
		if t.Content != "" {
			parts = append(parts, map[string]interface{}{"type": "text", "text": t.Content})
		}
		for _, img := range t.Images {
			parts = append(parts, map[string]interface{}{
				"type":      "image_url",
				"image_url": map[string]string{"url": img},
			})
		}
		return map[string]interface{}{"role": t.Role, "content": parts}
	}
	m := map[string]interface{}{"role": t.Role, "content": t.Content}
	if len(t.ToolCalls) > 0 {
		m["tool_calls"] = t.ToolCalls
	}
	if t.ToolCallID != "" {
		m["tool_call_id"] = t.ToolCallID
	}
	return m
}

type oaChatChunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			Reasoning string `json:"reasoning"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func toolDefs(tools []Tool) []oaToolDef {
	defs := make([]oaToolDef, 0, len(tools))
	for _, t := range tools {
		var d oaToolDef
		d.Type = "function"
		d.Function.Name = t.Name
		d.Function.Description = t.Description
		d.Function.Parameters = t.Parameters
		defs = append(defs, d)
	}
	return defs
}

// retryableError marks a transient provider failure (rate limit, 5xx, dropped
// connection) that is safe to retry because nothing has reached the UI yet.
type retryableError struct {
	msg        string
	retryAfter time.Duration
}

func (e *retryableError) Error() string { return e.msg }

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout,
		529: // "overloaded", used by some upstreams
		return true
	}
	return false
}

func parseRetryAfter(h string) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return 0
}

const streamMaxAttempts = 3

// StreamChat sends one streaming chat-completion request, retrying transient
// failures (429/5xx/network blips) with backoff. Retries only happen while nothing
// has been streamed to the UI callbacks — after that a retry would duplicate
// output, so mid-stream failures surface as errors instead.
func (c *openAICompat) StreamChat(ctx context.Context, model string, messages []ChatTurn, tools []Tool, effort string, cb StreamCallbacks) (StreamResult, error) {
	msgs := make([]interface{}, len(messages))
	for i, t := range messages {
		msgs[i] = toOAMessage(t)
	}
	reqBody := oaChatRequest{
		Model:         model,
		Messages:      msgs,
		Stream:        true,
		StreamOptions: map[string]interface{}{"include_usage": true},
	}
	if len(tools) > 0 {
		reqBody.Tools = toolDefs(tools)
	}
	switch {
	case effort != "":
		// An explicit per-tab effort wins over the global disable-thinking toggle.
		if c.listKind == "ollama" {
			reqBody.ReasoningEffort = effort
		} else {
			reqBody.Reasoning = map[string]interface{}{"effort": effort}
		}
	case c.disableReasoning:
		// Ollama understands reasoning_effort:none; OpenRouter uses reasoning:{exclude:true}.
		if c.listKind == "ollama" {
			reqBody.ReasoningEffort = "none"
		} else {
			reqBody.Reasoning = map[string]interface{}{"exclude": true}
		}
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return StreamResult{}, err
	}

	var lastErr error
	var lastRes StreamResult // partial output accompanying a mid-stream error
	for attempt := 0; attempt < streamMaxAttempts; attempt++ {
		res, emitted, serr := c.streamOnce(ctx, body, cb)
		if serr == nil {
			return res, nil
		}
		lastErr = serr
		lastRes = res
		re, retryable := serr.(*retryableError)
		if !retryable || emitted || attempt == streamMaxAttempts-1 {
			break
		}
		delay := time.Duration(1<<attempt) * time.Second
		if re.retryAfter > delay {
			delay = re.retryAfter
		}
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return StreamResult{}, ctx.Err()
		}
	}
	return lastRes, lastErr
}

// GenerateImage requests image output from an image-capable model (OpenRouter's
// modalities API; non-streaming). sourceImages (data URLs) are sent alongside
// the prompt for edit/variation requests. Returns the generated images as data
// URLs plus any accompanying text.
//
// Chat-based image models (gemini-image) serve ["image","text"]; dedicated
// generators (flux, recraft, …) serve only ["image"] and 404 on the combined
// request — so that failure retries image-only.
func (c *openAICompat) GenerateImage(ctx context.Context, model, prompt string, sourceImages []string) ([]string, string, error) {
	urls, text, err := c.generateImageModalities(ctx, model, prompt, sourceImages, []string{"image", "text"})
	if err != nil && strings.Contains(err.Error(), "output modalities") {
		return c.generateImageModalities(ctx, model, prompt, sourceImages, []string{"image"})
	}
	return urls, text, err
}

func (c *openAICompat) generateImageModalities(ctx context.Context, model, prompt string, sourceImages, modalities []string) ([]string, string, error) {
	var content interface{} = prompt
	if len(sourceImages) > 0 {
		parts := []interface{}{map[string]interface{}{"type": "text", "text": prompt}}
		for _, img := range sourceImages {
			parts = append(parts, map[string]interface{}{
				"type":      "image_url",
				"image_url": map[string]interface{}{"url": img},
			})
		}
		content = parts
	}
	reqBody := oaChatRequest{
		Model:      model,
		Messages:   []interface{}{map[string]interface{}{"role": "user", "content": content}},
		Modalities: modalities,
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.chatURL, bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20)) // images arrive base64-inline
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("image generation failed (%d): %s", resp.StatusCode, clip(string(data), 300))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				Images  []struct {
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"images"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, "", fmt.Errorf("bad image response: %w", err)
	}
	if len(out.Choices) == 0 {
		return nil, "", fmt.Errorf("image model returned no choices")
	}
	msg := out.Choices[0].Message
	var urls []string
	for _, im := range msg.Images {
		if im.ImageURL.URL != "" {
			urls = append(urls, im.ImageURL.URL)
		}
	}
	if len(urls) == 0 {
		return nil, "", fmt.Errorf("model returned no images (is %q an image-generation model?)", model)
	}
	return urls, msg.Content, nil
}

// GenerateVideo runs OpenRouter's async video job API: submit, poll until
// complete, download. frameImages (data URLs) seed image-to-video. onProgress
// (optional) receives status updates while polling. Returns the video bytes.
func (c *openAICompat) GenerateVideo(ctx context.Context, model, prompt string, frameImages []string, onProgress func(status string, elapsed time.Duration)) ([]byte, error) {
	base := strings.TrimSuffix(c.chatURL, "/chat/completions")
	submit := map[string]interface{}{"model": model, "prompt": prompt}
	// frame_images entries are objects, not bare URLs: the first image is the
	// video's first frame, a second one its last frame. Any further images go
	// in as style references (input_references).
	if len(frameImages) > 0 {
		frame := func(url, frameType string) map[string]interface{} {
			return map[string]interface{}{
				"type":       "image_url",
				"image_url":  map[string]interface{}{"url": url},
				"frame_type": frameType,
			}
		}
		frames := []interface{}{frame(frameImages[0], "first_frame")}
		if len(frameImages) > 1 {
			frames = append(frames, frame(frameImages[1], "last_frame"))
		}
		submit["frame_images"] = frames
		if len(frameImages) > 2 {
			var refs []interface{}
			for _, u := range frameImages[2:] {
				refs = append(refs, map[string]interface{}{
					"type":      "image_url",
					"image_url": map[string]interface{}{"url": u},
				})
			}
			submit["input_references"] = refs
		}
	}
	var job struct {
		ID         string `json:"id"`
		PollingURL string `json:"polling_url"`
		Status     string `json:"status"`
		Error      any    `json:"error"`
	}
	if err := c.postJSON(ctx, base+"/videos", submit, &job); err != nil {
		return nil, err
	}
	if job.ID == "" {
		return nil, fmt.Errorf("video submission returned no job id")
	}
	pollURL := job.PollingURL
	if pollURL == "" {
		pollURL = base + "/videos/" + job.ID
	}

	start := time.Now()
	const pollEvery = 15 * time.Second
	const maxWait = 15 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollEvery):
		}
		var st struct {
			Status       string   `json:"status"`
			UnsignedURLs []string `json:"unsigned_urls"`
			Error        any      `json:"error"`
		}
		if err := c.getJSON(ctx, pollURL, &st); err != nil {
			return nil, err
		}
		if onProgress != nil {
			onProgress(st.Status, time.Since(start))
		}
		switch st.Status {
		case "completed":
			if len(st.UnsignedURLs) == 0 {
				return nil, fmt.Errorf("video completed but no download URL returned")
			}
			return c.download(ctx, st.UnsignedURLs[0])
		case "failed", "cancelled", "error":
			return nil, fmt.Errorf("video generation %s: %v", st.Status, st.Error)
		}
		if time.Since(start) > maxWait {
			return nil, fmt.Errorf("video generation timed out after %s (job %s)", maxWait, job.ID)
		}
	}
}

// postJSON / getJSON / download are small authenticated HTTP helpers for the
// non-streaming job APIs.
func (c *openAICompat) postJSON(ctx context.Context, url string, body interface{}, out interface{}) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.doJSON(req, out)
}

func (c *openAICompat) getJSON(ctx context.Context, url string, out interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	return c.doJSON(req, out)
}

func (c *openAICompat) doJSON(req *http.Request, out interface{}) error {
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %d: %s", req.Method, req.URL.Path, resp.StatusCode, clip(string(data), 300))
	}
	return json.Unmarshal(data, out)
}

func (c *openAICompat) download(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("video download failed: %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512<<20))
}

// streamOnce performs a single request/stream cycle. The returned bool reports
// whether any delta reached a UI callback (which makes the attempt non-retryable).
func (c *openAICompat) streamOnce(ctx context.Context, body []byte, cb StreamCallbacks) (StreamResult, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.chatURL, bytes.NewReader(body))
	if err != nil {
		return StreamResult{}, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return StreamResult{}, false, ctx.Err()
		}
		return StreamResult{}, false, &retryableError{msg: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := fmt.Sprintf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
		if isRetryableStatus(resp.StatusCode) {
			return StreamResult{}, false, &retryableError{msg: msg, retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
		}
		return StreamResult{}, false, fmt.Errorf("%s", msg)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)

	hasUI := cb.OnText != nil || cb.OnReasoning != nil || cb.OnToolStart != nil || cb.OnToolArgs != nil
	emitted := false

	var content strings.Builder
	var reasoning strings.Builder
	acc := map[int]*ToolCall{}
	var order []int
	finish := ""
	promptTokens, completionTokens := 0, 0

	// assemble returns what has accumulated so far — used both for the final
	// result and to hand partial output back alongside mid-stream errors, so the
	// caller can keep text the user already saw.
	assemble := func() StreamResult {
		res := StreamResult{
			Content:          content.String(),
			Reasoning:        reasoning.String(),
			Finish:           finish,
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
		}
		for _, idx := range order {
			res.ToolCalls = append(res.ToolCalls, *acc[idx])
		}
		return res
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk oaChatChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil {
			if emitted {
				return assemble(), true, fmt.Errorf("%s", chunk.Error.Message)
			}
			return StreamResult{}, false, &retryableError{msg: chunk.Error.Message}
		}
		if chunk.Usage != nil {
			promptTokens = chunk.Usage.PromptTokens
			completionTokens = chunk.Usage.CompletionTokens
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		ch := chunk.Choices[0]
		if ch.Delta.Content != "" {
			content.WriteString(ch.Delta.Content)
			if cb.OnText != nil {
				cb.OnText(ch.Delta.Content)
			}
			emitted = emitted || hasUI
		}
		if ch.Delta.Reasoning != "" {
			reasoning.WriteString(ch.Delta.Reasoning)
			if cb.OnReasoning != nil {
				cb.OnReasoning(ch.Delta.Reasoning)
			}
			emitted = emitted || hasUI
		}
		for _, tc := range ch.Delta.ToolCalls {
			cur, ok := acc[tc.Index]
			if !ok {
				cur = &ToolCall{Type: "function"}
				acc[tc.Index] = cur
				order = append(order, tc.Index)
			}
			if tc.ID != "" {
				cur.ID = tc.ID
			}
			nameWasEmpty := cur.Function.Name == ""
			if tc.Function.Name != "" {
				cur.Function.Name = tc.Function.Name
			}
			if nameWasEmpty && cur.Function.Name != "" && cb.OnToolStart != nil {
				cb.OnToolStart(tc.Index, cur.ID, cur.Function.Name)
			}
			if tc.Function.Arguments != "" {
				cur.Function.Arguments += tc.Function.Arguments
				if cb.OnToolArgs != nil {
					cb.OnToolArgs(tc.Index, tc.Function.Arguments)
				}
			}
			emitted = emitted || hasUI
		}
		if ch.FinishReason != nil {
			finish = *ch.FinishReason
		}
	}
	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil {
			return assemble(), emitted, ctx.Err()
		}
		if emitted {
			return assemble(), true, err
		}
		return StreamResult{}, false, &retryableError{msg: err.Error()}
	}

	return assemble(), emitted, nil
}

func (c *openAICompat) ListModels(ctx context.Context) ([]ModelInfo, error) {
	return c.listModelsURL(ctx, c.listURL)
}

// ListGenModels lists models that can GENERATE the given output modality
// ("image" | "video"). The main OpenRouter catalog only covers chat-API
// models — dedicated generators (flux, veo, sora, …) are only returned when
// filtering by output modality — so this queries the filtered catalog.
// Ollama has no such catalog: returns the plain list.
func (c *openAICompat) ListGenModels(ctx context.Context, modality string) ([]ModelInfo, error) {
	if c.listKind == "ollama" {
		return c.listModelsURL(ctx, c.listURL)
	}
	models, err := c.listModelsURL(ctx, c.listURL+"?output_modalities="+modality)
	if err != nil {
		return nil, err
	}
	// The filtered catalog may omit architecture fields; mark capability
	// explicitly since the query itself guarantees it.
	for i := range models {
		switch modality {
		case "image":
			models[i].OutputsImages = true
		case "video":
			models[i].OutputsVideo = true
		}
	}
	return models, nil
}

func (c *openAICompat) listModelsURL(ctx context.Context, url string) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if c.listKind == "ollama" {
		var out struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, err
		}
		models := make([]ModelInfo, 0, len(out.Models))
		for _, m := range out.Models {
			models = append(models, ModelInfo{ID: m.Name, Name: m.Name})
		}
		return models, nil
	}

	var out struct {
		Data []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			ContextLength int    `json:"context_length"`
			Architecture  struct {
				Modality         string   `json:"modality"`
				InputModalities  []string `json:"input_modalities"`
				OutputModalities []string `json:"output_modalities"`
			} `json:"architecture"`
			SupportedParameters []string `json:"supported_parameters"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	models := make([]ModelInfo, 0, len(out.Data))
	for _, m := range out.Data {
		name := m.Name
		if name == "" {
			name = m.ID
		}
		img := false
		for _, mod := range m.Architecture.InputModalities {
			if mod == "image" {
				img = true
			}
		}
		if !img && strings.Contains(strings.Split(m.Architecture.Modality, "->")[0], "image") {
			img = true
		}
		imgOut, vidOut := false, false
		for _, mod := range m.Architecture.OutputModalities {
			switch mod {
			case "image":
				imgOut = true
			case "video":
				vidOut = true
			}
		}
		reasoning := false
		for _, p := range m.SupportedParameters {
			if p == "reasoning" {
				reasoning = true
			}
		}
		models = append(models, ModelInfo{
			ID: m.ID, Name: name, ContextLength: m.ContextLength,
			SupportsImages: img, SupportsReasoning: reasoning,
			OutputsImages: imgOut, OutputsVideo: vidOut,
		})
	}
	return models, nil
}

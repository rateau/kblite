package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client parle à n'importe quelle API compatible OpenAI : OpenAI, Mistral,
// vLLM, ou un modèle maison. Seul /chat/completions est utilisé.
type Client struct {
	BaseURL string
	APIKey  string
	Model   string
	HTTP    *http.Client
}

func NewClient(baseURL, apiKey, model string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Model:   model,
		HTTP:    &http.Client{Timeout: 3 * time.Minute},
	}
}

// JSON envoie un prompt système et un message, et décode la réponse JSON dans out.
func (c *Client) JSON(ctx context.Context, system, user string, out any) error {
	return c.json(ctx, system, user, out, nil)
}

// JSONTemp is JSON with an explicit temperature, used when a call must be deterministic.
func (c *Client) JSONTemp(ctx context.Context, system, user string, temperature float64, out any) error {
	return c.json(ctx, system, user, out, &temperature)
}

func (c *Client) json(ctx context.Context, system, user string, out any, temperature *float64) error {
	payload := map[string]any{
		"model": c.Model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		"response_format": map[string]string{"type": "json_object"},
	}
	if temperature != nil {
		payload["temperature"] = *temperature
	}
	reqBody, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("appel LLM : %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("appel LLM : HTTP %d : %s", resp.StatusCode, truncate(string(raw), 300))
	}

	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Choices) == 0 {
		return fmt.Errorf("réponse LLM illisible : %s", truncate(string(raw), 300))
	}
	content := strings.TrimSpace(r.Choices[0].Message.Content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	if err := json.Unmarshal([]byte(content), out); err != nil {
		return fmt.Errorf("le LLM n'a pas renvoyé le JSON attendu : %s", truncate(content, 300))
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Embed renvoie un vecteur par texte, via /embeddings, dans l'ordre des entrées.
func (c *Client) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	reqBody, _ := json.Marshal(map[string]any{"model": c.Model, "input": inputs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/embeddings", bytes.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("appel embeddings : %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("appel embeddings : HTTP %d : %s", resp.StatusCode, truncate(string(raw), 300))
	}
	var r struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Data) != len(inputs) {
		return nil, fmt.Errorf("réponse embeddings illisible : %s", truncate(string(raw), 300))
	}
	out := make([][]float32, len(inputs))
	for _, d := range r.Data {
		if d.Index < 0 || d.Index >= len(out) || len(d.Embedding) == 0 {
			return nil, fmt.Errorf("réponse embeddings incohérente")
		}
		out[d.Index] = d.Embedding
	}
	return out, nil
}

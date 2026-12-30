package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type LLM struct {
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
	Model   string `json:"model"`
}

// Embed configure le modèle d'embeddings (recherche par le sens). Sans
// modèle, la recherche reste par mots-clés. base_url et api_key reprennent
// ceux de llm s'ils sont vides.
type Embed struct {
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
	Model   string `json:"model"`
}

type Config struct {
	// ID identifie la base, par exemple k7m2-9qdx-h4fn. En version hébergée,
	// c'est son sous-domaine (k7m2-9qdx-h4fn.kblite.ai) ; il suit la base
	// quand on l'exporte ou qu'on la rapatrie chez soi.
	ID     string `json:"id"`
	Listen string `json:"listen"`
	Token  string `json:"token"`
	LLM    LLM    `json:"llm"`
	Embed  Embed  `json:"embed"`

	// AgentsPublish laisse les agents (MCP) publier directement les fiches
	// nouvelles qu'ils proposent. Les mises à jour de fiches existantes
	// passent toujours par la validation. Faux par défaut.
	AgentsPublish bool `json:"agents_publish"`

	// AllowPublicLLM conserve l'ancien base_url public écrit par kb init.
	// Sans ce drapeau (ou KB_ALLOW_PUBLIC_LLM=1), l'ouverture de la base
	// efface cette valeur héritée.
	AllowPublicLLM bool `json:"allow_public_llm,omitempty"`

	Analysis Analysis `json:"analysis"`

	legacyPublicLLMCleared bool `json:"-"`
}

// LegacyPublicLLMBaseURL is the public default written by older kb init.
// It is kept only so Open can recognise and clear that inherited value.
const LegacyPublicLLMBaseURL = "https://api.openai.com/v1"

func (c Config) LegacyPublicLLMCleared() bool { return c.legacyPublicLLMCleared }

func publicLLMAllowed(c Config) bool {
	if c.AllowPublicLLM {
		return true
	}
	v := strings.TrimSpace(os.Getenv("KB_ALLOW_PUBLIC_LLM"))
	return v == "1" || strings.EqualFold(v, "true")
}

// Analysis règle la carte des sujets et la détection des trous.
type Analysis struct {
	// LogQueries enregistre le texte des recherches (sans identité) pour
	// mesurer la demande et repérer les questions sans réponse.
	LogQueries bool `json:"log_queries"`
	// RetentionDays : durée de conservation des recherches enregistrées.
	RetentionDays int `json:"retention_days"`
	// NightlyHour : heure locale de la routine de nuit (0-23), -1 pour la désactiver.
	NightlyHour int `json:"nightly_hour"`
	// GapThreshold : similarité (0-1) en dessous de laquelle une recherche est
	// jugée sans bonne réponse. Dépend du modèle d'embeddings ; à ajuster.
	GapThreshold float64 `json:"gap_threshold"`
}

const FileName = "kb.json"

func Default() Config {
	return Config{
		Listen: "127.0.0.1:8080",
		// BaseURL stays empty: kblite never contacts a public LLM endpoint
		// unless the operator sets llm.base_url or KB_LLM_BASE_URL.
		LLM: LLM{},
		Analysis: Analysis{
			LogQueries: true, RetentionDays: 90, NightlyHour: 3, GapThreshold: 0.5,
		},
	}
}

// Load lit kb.json dans root. Les variables KB_TOKEN, KB_LLM_BASE_URL,
// KB_LLM_API_KEY, KB_LLM_MODEL, KB_EMBED_BASE_URL, KB_EMBED_API_KEY et
// KB_EMBED_MODEL l'emportent sur le fichier, pour ne pas avoir à y écrire
// de secret.
func Load(root string) (Config, error) {
	c := Default()
	data, err := os.ReadFile(filepath.Join(root, FileName))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	if err == nil {
		if err := json.Unmarshal(data, &c); err != nil {
			return c, fmt.Errorf("%s : %w", FileName, err)
		}
	}
	env := map[string]*string{
		"KB_TOKEN":        &c.Token,
		"KB_LLM_BASE_URL": &c.LLM.BaseURL,
		"KB_LLM_API_KEY":  &c.LLM.APIKey,
		"KB_LLM_MODEL":    &c.LLM.Model,

		"KB_EMBED_BASE_URL": &c.Embed.BaseURL,
		"KB_EMBED_API_KEY":  &c.Embed.APIKey,
		"KB_EMBED_MODEL":    &c.Embed.Model,
	}
	for k, p := range env {
		if v := os.Getenv(k); v != "" {
			*p = v
		}
	}
	if c.Embed.BaseURL == "" {
		c.Embed.BaseURL = c.LLM.BaseURL
	}
	if c.Embed.APIKey == "" {
		c.Embed.APIKey = c.LLM.APIKey
	}
	if err := migrateLegacyPublicLLM(root, &c); err != nil {
		return c, err
	}
	return c, nil
}

// migrateLegacyPublicLLM clears the public base_url written by older kb init,
// unless the operator opted in. The file is rewritten so later opens stay local.
func migrateLegacyPublicLLM(root string, c *Config) error {
	if strings.TrimSpace(c.LLM.BaseURL) != LegacyPublicLLMBaseURL {
		return nil
	}
	if publicLLMAllowed(*c) || strings.TrimSpace(os.Getenv("KB_LLM_BASE_URL")) != "" {
		return nil
	}
	c.LLM.BaseURL = ""
	if strings.TrimSpace(c.Embed.BaseURL) == LegacyPublicLLMBaseURL {
		c.Embed.BaseURL = ""
	}
	c.legacyPublicLLMCleared = true

	path := filepath.Join(root, FileName)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("%s : %w", FileName, err)
	}
	if llm, ok := raw["llm"].(map[string]any); ok {
		if u, _ := llm["base_url"].(string); strings.TrimSpace(u) == LegacyPublicLLMBaseURL {
			llm["base_url"] = ""
		}
	}
	if embed, ok := raw["embed"].(map[string]any); ok {
		if u, _ := embed["base_url"].(string); strings.TrimSpace(u) == LegacyPublicLLMBaseURL {
			embed["base_url"] = ""
		}
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o600)
}

// CheckLLM fails when a chat model is configured without an explicit API URL.
// There is no fallback to a public provider.
func (c Config) CheckLLM() error {
	if strings.TrimSpace(c.LLM.Model) == "" {
		return nil
	}
	if strings.TrimSpace(c.LLM.BaseURL) == "" {
		return errors.New("llm.base_url (KB_LLM_BASE_URL) est requis dès qu'un modèle est configuré ; aucun endpoint public n'est utilisé par défaut")
	}
	return nil
}

// CheckEmbed fails when a remote embedding model is configured without a URL.
func (c Config) CheckEmbed() error {
	model := strings.TrimSpace(c.Embed.Model)
	if model == "" || model == "local" || strings.HasPrefix(model, "local:") {
		return nil
	}
	if strings.TrimSpace(c.Embed.BaseURL) == "" {
		return errors.New("embed.base_url (KB_EMBED_BASE_URL ou KB_LLM_BASE_URL) est requis pour un modèle d'embeddings distant ; aucun endpoint public n'est utilisé par défaut")
	}
	return nil
}

func Write(root string, c Config) error {
	data, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(filepath.Join(root, FileName), append(data, '\n'), 0o600)
}

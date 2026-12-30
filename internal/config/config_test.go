package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultHasNoPublicLLMEndpoint(t *testing.T) {
	c := Default()
	if c.LLM.BaseURL != "" {
		t.Fatalf("Default LLM base_url = %q, want empty (no public endpoint)", c.LLM.BaseURL)
	}
	if strings.Contains(strings.ToLower(c.LLM.BaseURL), "openai.com") {
		t.Fatal("Default must not point at OpenAI")
	}
}

func TestLoadDoesNotInventPublicLLMEndpoint(t *testing.T) {
	root := t.TempDir()
	t.Setenv("KB_LLM_MODEL", "local-model")
	t.Setenv("KB_LLM_BASE_URL", "")
	c, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM.Model != "local-model" {
		t.Fatalf("model = %q", c.LLM.Model)
	}
	if c.LLM.BaseURL != "" {
		t.Fatalf("KB_LLM_MODEL without KB_LLM_BASE_URL must not fill a public URL, got %q", c.LLM.BaseURL)
	}
}

func TestLoadKeepsExplicitBaseURL(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, FileName), []byte(`{"llm":{"base_url":"http://127.0.0.1:11434/v1","model":"llama"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_LLM_BASE_URL", "")
	c, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM.BaseURL != "http://127.0.0.1:11434/v1" {
		t.Fatalf("explicit base_url lost: %q", c.LLM.BaseURL)
	}
}

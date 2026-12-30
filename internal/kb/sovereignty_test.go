package kb

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenFailsWhenLLMModelHasNoBaseURL(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "local-model")
	t.Setenv("KB_LLM_BASE_URL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	// Init must not write a public default into kb.json.
	raw, err := os.ReadFile(filepath.Join(root, "kb.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "api.openai.com") {
		t.Fatalf("kb init wrote a public LLM endpoint:\n%s", raw)
	}
	k, err := Open(root)
	if err != nil {
		t.Fatalf("search/resync must still open without an LLM URL: %v", err)
	}
	defer k.Close()
	if k.Agent != nil {
		t.Fatal("LLM agent must stay disabled without a base URL")
	}
	if _, err := k.Search(context.Background(), "fiche", Filter{}, 5); err != nil {
		t.Fatalf("keyword search: %v", err)
	}
	if _, err := k.Resync(); err != nil {
		t.Fatalf("resync: %v", err)
	}
	if _, err := k.Add(context.Background(), "note", ""); err == nil {
		t.Fatal("add must fail when the LLM model has no base URL")
	} else if !strings.Contains(err.Error(), "base_url") && !strings.Contains(err.Error(), "KB_LLM_BASE_URL") {
		t.Fatalf("error should name the missing URL: %v", err)
	}
}

func TestLegacyOpenAIDefaultIsClearedUnlessOptedIn(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_LLM_BASE_URL", "")
	t.Setenv("KB_ALLOW_PUBLIC_LLM", "")
	root := t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	legacy := []byte(`{"id":"k7m2-9qdx-h4fn","llm":{"base_url":"https://api.openai.com/v1","api_key":"","model":"gpt-test"}}` + "\n")
	if err := os.WriteFile(filepath.Join(root, "kb.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	k.Close()
	raw, _ := os.ReadFile(filepath.Join(root, "kb.json"))
	if strings.Contains(string(raw), "api.openai.com") {
		t.Fatalf("legacy default was not cleared:\n%s", raw)
	}

	if err := os.WriteFile(filepath.Join(root, "kb.json"), []byte(`{"id":"k7m2-9qdx-h4fn","allow_public_llm":true,"llm":{"base_url":"https://api.openai.com/v1","model":""}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	k.Close()
	raw, _ = os.ReadFile(filepath.Join(root, "kb.json"))
	if !strings.Contains(string(raw), "api.openai.com") {
		t.Fatal("explicit allow_public_llm must keep the public URL")
	}
}

func TestRepoHasNoHardcodedOpenAIEndpoint(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			name := info.Name()
			if name == ".git" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, "_test.go") {
			return nil
		}
		switch filepath.Ext(p) {
		case ".go", ".md", ".json", ".yml", ".yaml", ".sh":
		default:
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), "api.openai.com") {
			// The legacy default may appear only as the migration sentinel.
			if filepath.Base(p) != "config.go" {
				t.Errorf("%s still hard-codes api.openai.com", p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

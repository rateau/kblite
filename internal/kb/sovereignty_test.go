package kb

import (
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
	_, err = Open(root)
	if err == nil {
		t.Fatal("Open must fail when the LLM model is set without a base URL")
	}
	if !strings.Contains(err.Error(), "base_url") && !strings.Contains(err.Error(), "KB_LLM_BASE_URL") {
		t.Fatalf("error should name the missing URL: %v", err)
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
			t.Errorf("%s still hard-codes api.openai.com", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

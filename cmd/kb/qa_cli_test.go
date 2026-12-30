package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIResyncCountsFirstIndex(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := t.TempDir()
	if err := run([]string{"-root", root, "init"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "note-qa.md"),
		[]byte("---\ntitle: Note QA\nlang: fr\n---\nLe préavis est d'un mois.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := run([]string{"-root", root, "resync"}); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(out, "0 ajoutée(s)") {
		t.Fatalf("first resync reported 0 added while the note is indexed:\n%s", out)
	}
	if !strings.Contains(out, "ajoutée(s)") {
		t.Fatalf("unexpected resync output:\n%s", out)
	}
}

func TestCLISearchAndResyncWorkWithoutLLMURL(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "local-model")
	t.Setenv("KB_LLM_BASE_URL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := t.TempDir()
	if err := kbInitForTest(t, root); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-root", root, "search", "fiche"}); err != nil {
		t.Fatalf("search must fall back to keywords: %v", err)
	}
	if err := run([]string{"-root", root, "resync"}); err != nil {
		t.Fatalf("resync must work without an LLM URL: %v", err)
	}
}

func TestCLIDoctorReportsLegacyPublicLLMCleared(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_LLM_BASE_URL", "")
	t.Setenv("KB_ALLOW_PUBLIC_LLM", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := t.TempDir()
	if err := kbInitForTest(t, root); err != nil {
		t.Fatal(err)
	}
	legacy := []byte(`{"id":"k7m2-9qdx-h4fn","llm":{"base_url":"https://api.openai.com/v1","model":""}}` + "\n")
	if err := os.WriteFile(filepath.Join(root, "kb.json"), legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		_ = cmdDoctor(root, []string{"-offline"})
	})
	if !strings.Contains(out, "ancien défaut public") && !strings.Contains(out, "base_url") {
		t.Fatalf("doctor should report the cleared legacy URL:\n%s", out)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "kb.json"))
	if strings.Contains(string(raw), "api.openai.com") {
		t.Fatalf("doctor/open should have rewritten kb.json:\n%s", raw)
	}
}

func TestCLIDoctorReportsMissingLLMBaseURL(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "local-model")
	t.Setenv("KB_LLM_BASE_URL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := t.TempDir()
	if err := kbInitForTest(t, root); err != nil {
		t.Fatal(err)
	}
	var err error
	out := captureStdout(t, func() {
		err = cmdDoctor(root, []string{"-offline"})
	})
	if err == nil {
		t.Fatalf("doctor must fail when LLM model is set without base URL:\n%s", out)
	}
	combined := out + err.Error()
	if !strings.Contains(combined, "base_url") && !strings.Contains(combined, "KB_LLM_BASE_URL") {
		t.Fatalf("doctor should report the missing LLM URL:\n%s\n%v", out, err)
	}
	if strings.Contains(combined, "api.openai.com") {
		t.Fatalf("doctor must not fall back to OpenAI:\n%s", combined)
	}
}

func kbInitForTest(t *testing.T, root string) error {
	t.Helper()
	return run([]string{"-root", root, "init"})
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	fn()
	w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	io.Copy(&buf, r)
	r.Close()
	return buf.String()
}

package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	home := t.TempDir()
	desktop := filepath.Join(home, ".config", "Claude")
	os.MkdirAll(desktop, 0o755)
	// Configuration existante avec un autre serveur : il doit rester.
	os.WriteFile(filepath.Join(desktop, "claude_desktop_config.json"),
		[]byte(`{"mcpServers":{"autre":{"command":"x"}},"theme":"dark"}`), 0o644)
	os.MkdirAll(filepath.Join(home, ".cursor"), 0o755)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	os.WriteFile(filepath.Join(home, ".claude", "CLAUDE.md"), []byte("# Mes consignes\nRéponds en français."), 0o644)

	var calls [][]string
	o := Options{Exe: "/usr/local/bin/kb", Root: "/srv/ma base", Home: home, GOOS: "linux", Rules: true,
		Claude: func(a ...string) error { calls = append(calls, a); return nil }}
	acts, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, a := range acts {
		status[a.App] = a.Status
	}
	for _, app := range []string{"Claude Desktop", "Cursor", "Claude Code", "Cursor (consignes)", "Claude Code (consignes)"} {
		if status[app] != "added" {
			t.Fatalf("%s : %v", app, acts)
		}
	}

	var cfg map[string]any
	data, _ := os.ReadFile(filepath.Join(desktop, "claude_desktop_config.json"))
	json.Unmarshal(data, &cfg)
	servers := cfg["mcpServers"].(map[string]any)
	if servers["autre"] == nil || cfg["theme"] != "dark" {
		t.Fatal("configuration existante perdue")
	}
	kb := servers["kblite"].(map[string]any)
	if kb["command"] != "/usr/local/bin/kb" || strings.Join(toStrings(kb["args"]), " ") != "-root /srv/ma base mcp" {
		t.Fatalf("serveur : %v", kb)
	}
	if _, err := os.Stat(filepath.Join(desktop, "claude_desktop_config.json.bak")); err != nil {
		t.Fatal("pas de sauvegarde")
	}
	if len(calls) != 2 || calls[1][len(calls[1])-1] != "mcp" || calls[1][4] != "kblite" {
		t.Fatalf("CLI Claude Code : %v", calls)
	}
	md, _ := os.ReadFile(filepath.Join(home, ".claude", "CLAUDE.md"))
	if !strings.HasPrefix(string(md), "# Mes consignes\nRéponds en français.\n\n") || !strings.Contains(string(md), "call `remember` on your own") {
		t.Fatalf("CLAUDE.md :\n%s", md)
	}
	mdc, _ := os.ReadFile(filepath.Join(home, ".cursor", "rules", "kblite-memory.mdc"))
	if !strings.HasPrefix(string(mdc), "---\ndescription:") {
		t.Fatalf("règle Cursor :\n%s", mdc)
	}

	// Deuxième passage : rien ne change, rien n'est dupliqué.
	acts, _ = Run(o)
	for _, a := range acts {
		if a.App != "Claude Code" && a.Status != "unchanged" {
			t.Fatalf("second passage : %+v", a)
		}
	}
	md2, _ := os.ReadFile(filepath.Join(home, ".claude", "CLAUDE.md"))
	if string(md2) != string(md) {
		t.Fatal("consignes dupliquées")
	}

	// Configuration illisible : laissée telle quelle.
	bad := filepath.Join(home, ".cursor", "mcp.json")
	os.WriteFile(bad, []byte("{pas du json"), 0o644)
	acts, _ = Run(o)
	for _, a := range acts {
		if a.App == "Cursor" && a.Status != "skipped" {
			t.Fatalf("fichier illisible : %+v", a)
		}
	}
	if b, _ := os.ReadFile(bad); string(b) != "{pas du json" {
		t.Fatal("fichier illisible écrasé")
	}

	// Simulation : rien n'est écrit.
	home2 := t.TempDir()
	os.MkdirAll(filepath.Join(home2, ".cursor"), 0o755)
	o.Home, o.DryRun = home2, true
	Run(o)
	if _, err := os.Stat(filepath.Join(home2, ".cursor", "mcp.json")); err == nil {
		t.Fatal("simulation : fichier écrit")
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

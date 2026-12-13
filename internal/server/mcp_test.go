package server

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rateau/kblite/internal/kb"
)

// Démarre le serveur MCP et appelle chaque outil en lecture : AddTool panique
// si un schéma d'entrée ou de sortie ne peut pas être construit.
func TestMCPTools(t *testing.T) {
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	root := t.TempDir()
	if err := kb.Init(root); err != nil {
		t.Fatal(err)
	}
	k, err := kb.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	ctx := context.Background()
	if _, err := k.Analyze(ctx); err != nil {
		t.Fatal(err)
	}

	server := NewMCP(k, "test")
	ct, st := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"ask", "search", "get", "list", "propose", "remember", "topics", "gaps"} {
		if !names[want] {
			t.Fatalf("outil %s absent : %v", want, names)
		}
	}
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"remember", map[string]any{"text": "Le client Acme préfère le matin."}},
		{"search", map[string]any{"query": "client Acme matin", "kind": "memory"}},
		{"ask", map[string]any{"question": "Quand rappeler le client Acme ?"}},
		{"topics", map[string]any{}},
		{"gaps", map[string]any{}},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: call.name, Arguments: call.args})
		if err != nil || res.IsError {
			t.Fatalf("%s : %v %+v", call.name, err, res)
		}
	}
}

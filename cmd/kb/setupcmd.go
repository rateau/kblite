package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rateau/kblite/internal/config"
	"github.com/rateau/kblite/internal/kb"
	"github.com/rateau/kblite/internal/server"
	"github.com/rateau/kblite/internal/setup"
	"github.com/rateau/kblite/internal/vault"
)

// cmdSetup branche la base dans Claude Desktop, Claude Code et Cursor.
func cmdSetup(root string, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	name := fs.String("name", "kblite", "nom du serveur MCP dans les applications")
	noRules := fs.Bool("no-rules", false, "ne pas écrire les consignes de mémoire automatique")
	dry := fs.Bool("dry-run", false, "afficher sans rien modifier")
	withEnv := fs.Bool("env", false, "recopier les variables KB_* et HF_* de ce terminal dans la configuration des applications")
	if err := fs.Parse(args); err != nil {
		return err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(abs, config.FileName)); err != nil {
		return fmt.Errorf("pas de base dans %s : lancez `kb init` d'abord, ou précisez -root", abs)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	env := map[string]string{}
	var shellOnly []string
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "KB_") || strings.HasPrefix(k, "HF_") {
			if *withEnv {
				env[k] = v
			} else {
				shellOnly = append(shellOnly, k)
			}
		}
	}
	if len(env) == 0 {
		env = nil
	}
	acts, err := setup.Run(setup.Options{Name: *name, Exe: exe, Root: abs, Home: home, GOOS: runtime.GOOS,
		AppData: os.Getenv("APPDATA"), Env: env, Rules: !*noRules, DryRun: *dry})
	if err != nil {
		return err
	}
	labels := map[string]string{"added": "ajouté", "updated": "mis à jour", "unchanged": "déjà à jour",
		"skipped": "ignoré", "manual": "à faire"}
	changed := false
	for _, a := range acts {
		line := fmt.Sprintf("  %-26s %s", a.App, labels[a.Status])
		if a.Path != "" && a.Status != "skipped" {
			line += "  " + a.Path
		}
		if a.Note != "" {
			line += "  (" + a.Note + ")"
		}
		fmt.Println(line)
		changed = changed || a.Status == "added" || a.Status == "updated"
	}
	if *dry {
		fmt.Println("Simulation : rien n'a été modifié.")
		return nil
	}
	if changed {
		fmt.Println("Redémarrez les applications pour qu'elles chargent kblite. Les anciens fichiers sont gardés en .bak.")
	}
	if len(shellOnly) > 0 {
		sort.Strings(shellOnly)
		fmt.Printf("Attention : %s sont définies dans ce terminal, mais les applications ne les verront pas.\n", strings.Join(shellOnly, ", "))
		fmt.Println("  Mettez les réglages dans kb.json, ou relancez avec -env pour les recopier dans leur configuration.")
	}
	return nil
}

// cmdDoctor vérifie la base, ses modèles et le serveur MCP.
func cmdDoctor(root string, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	offline := fs.Bool("offline", false, "ne pas appeler le modèle ni le service d'embeddings")
	if err := fs.Parse(args); err != nil {
		return err
	}
	failed := 0
	check := func(ok bool, label, detail string) {
		mark := "✓"
		if !ok {
			mark, failed = "✗", failed+1
		}
		if detail != "" {
			label += " : " + detail
		}
		fmt.Printf("%s %s\n", mark, label)
	}
	abs, _ := filepath.Abs(root)
	cfg, err := config.Load(abs)
	if err != nil {
		check(false, "base", err.Error())
		return errors.New("base introuvable")
	}
	check(true, "base "+cfg.ID, abs)

	if cfg.LegacyPublicLLMCleared() {
		fmt.Println("· llm.base_url : ancien défaut public hérité de kb init effacé")
	} else if strings.TrimSpace(cfg.LLM.BaseURL) == config.LegacyPublicLLMBaseURL {
		fmt.Println("· llm.base_url : endpoint public conservé (allow_public_llm ou KB_ALLOW_PUBLIC_LLM)")
	}
	if err := cfg.CheckLLM(); err != nil {
		check(false, "modèle de langage", err.Error())
	}
	if err := cfg.CheckEmbed(); err != nil {
		check(false, "recherche par le sens", err.Error())
	}

	if _, err := os.Stat(filepath.Join(abs, vault.KeyringFile)); err == nil {
		_, _, err := kb.Unlock(abs)
		check(err == nil, "chiffrement", errText(err, "base chiffrée, identité trouvée"))
		if err != nil {
			return errors.New("base chiffrée illisible sans identité")
		}
	} else {
		fmt.Println("· chiffrement : base en clair (kb encrypt pour la chiffrer)")
	}

	k, err := kb.Open(abs)
	if err != nil && (cfg.CheckLLM() != nil || cfg.CheckEmbed() != nil) {
		return fmt.Errorf("%d vérification(s) en échec", failed)
	}
	check(err == nil, "index", errText(err, ""))
	if err != nil {
		return err
	}
	defer k.Close()
	docs, _ := k.Store.List(kb.Filter{Kind: kb.KindDoc})
	mems, _ := k.Store.List(kb.Filter{Kind: kb.KindMemory})
	check(true, "contenu", fmt.Sprintf("%d fiche(s), %d mémoire(s)", len(docs), len(mems)))
	_, err = k.Store.Search("test", kb.Filter{}, 1)
	check(err == nil, "recherche par mots-clés", errText(err, "ok"))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch {
	case k.Embedder == nil && cfg.Embed.Model != "":
		check(false, "recherche par le sens", "modèle "+cfg.Embed.Model+" indisponible (voir le message ci-dessus)")
	case k.Embedder == nil:
		fmt.Println("· recherche par le sens : désactivée (\"embed\": {\"model\": \"local\"} après kb model pull)")
	case *offline && !strings.HasPrefix(k.Embedder.Model, "local"):
		fmt.Println("· recherche par le sens : " + k.Embedder.Model + " (non testée hors ligne)")
	default:
		v, err := k.Embedder.Embed(ctx, []string{"test"})
		if err == nil && (len(v) != 1 || len(v[0]) == 0) {
			err = errors.New("vecteur vide")
		}
		check(err == nil, "recherche par le sens", errText(err, fmt.Sprintf("%s, %d dimensions", k.Embedder.Model, lenFirst(v))))
	}
	switch {
	case cfg.CheckLLM() != nil:
		// already reported above
	case k.Agent == nil:
		fmt.Println("· modèle de langage : désactivé (llm.model dans kb.json) ; ask renvoie la meilleure fiche")
	case *offline:
		fmt.Println("· modèle de langage : " + cfg.LLM.Model + " (non testé hors ligne)")
	default:
		var out struct {
			OK bool `json:"ok"`
		}
		err := k.Agent.LLM.JSON(ctx, `Return only this JSON: {"ok":true}`, "ping", &out)
		if err == nil && !out.OK {
			err = errors.New("réponse inattendue")
		}
		check(err == nil, "modèle de langage", errText(err, cfg.LLM.Model))
	}

	// Serveur MCP, en mémoire : les outils se listent.
	cs, ss := mcp.NewInMemoryTransports()
	srv := server.NewMCP(k, version)
	sess, err := srv.Connect(ctx, ss, nil)
	if err == nil {
		defer sess.Close()
		client := mcp.NewClient(&mcp.Implementation{Name: "doctor", Version: version}, nil)
		var c *mcp.ClientSession
		if c, err = client.Connect(ctx, cs, nil); err == nil {
			defer c.Close()
			var tools *mcp.ListToolsResult
			if tools, err = c.ListTools(ctx, nil); err == nil {
				check(true, "serveur MCP", fmt.Sprintf("%d outils", len(tools.Tools)))
			}
		}
	}
	if err != nil {
		check(false, "serveur MCP", err.Error())
	}
	if failed > 0 {
		return fmt.Errorf("%d vérification(s) en échec", failed)
	}
	fmt.Println("Tout est prêt. `kb setup` branche la base dans Claude Desktop, Claude Code et Cursor.")
	return nil
}

func errText(err error, ok string) string {
	if err != nil {
		return err.Error()
	}
	return ok
}

func lenFirst(v [][]float32) int {
	if len(v) == 0 {
		return 0
	}
	return len(v[0])
}

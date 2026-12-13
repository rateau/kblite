package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"

	"github.com/rateau/kblite/internal/embed"
)

// cmdModel gère les modèles d'embeddings locaux.
func cmdModel(args []string) error {
	if len(args) == 0 || args[0] != "pull" || len(args) > 2 {
		return errors.New("usage : kb model pull [auteur/nom]   (défaut : " + embed.DefaultModel + ")")
	}
	repo := embed.DefaultModel
	if len(args) == 2 {
		repo = args[1]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	fmt.Printf("Téléchargement de %s…\n", repo)
	dir, err := embed.Pull(ctx, repo, os.Stdout)
	if err != nil {
		return err
	}
	m, err := embed.Load(dir)
	if err != nil {
		return err
	}
	defer m.Close()
	name := "local"
	if repo != embed.DefaultModel {
		name = "local:" + repo
	}
	fmt.Printf("Modèle prêt dans %s (%d dimensions).\n", dir, m.Dim)
	fmt.Printf("Pour l'utiliser, dans kb.json : \"embed\": {\"model\": %q}  (ou KB_EMBED_MODEL=%s)\n", name, name)
	return nil
}

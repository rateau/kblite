package kb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rateau/kblite/internal/agent"
	"github.com/rateau/kblite/internal/config"
	"github.com/rateau/kblite/internal/embed"
)

// Embedder calcule les vecteurs des textes : par un service compatible
// OpenAI, ou dans le binaire avec un modèle local ("model": "local").
type Embedder struct {
	// Model identifie le modèle ; il est enregistré avec chaque vecteur, et
	// changer de modèle fait tout recalculer.
	Model string
	fn    func(ctx context.Context, texts []string) ([][]float32, error)
}

func (e *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return e.fn(ctx, texts)
}

// newEmbedder lit la configuration :
//
//	"model": "local"                       modèle local par défaut
//	"model": "local:auteur/nom"            autre modèle du Hub, téléchargé par kb model pull
//	"model": "local:/chemin/vers/modèle"   dossier d'un modèle Model2Vec
//	"model": "text-embedding-3-small"      service compatible OpenAI (base_url, api_key)
func newEmbedder(root string, c config.Embed) (*Embedder, error) {
	name, ok := strings.CutPrefix(c.Model, "local")
	if !ok || name != "" && name[0] != ':' {
		cl := agent.NewClient(c.BaseURL, c.APIKey, c.Model)
		return &Embedder{Model: c.Model, fn: cl.Embed}, nil
	}
	name = strings.TrimPrefix(name, ":")
	if name == "" {
		name = embed.DefaultModel
	}
	dir, id, err := localModelDir(root, name)
	if err != nil {
		return nil, err
	}
	m, err := embed.Shared(dir)
	if err != nil {
		if _, statErr := os.Stat(dir); os.IsNotExist(statErr) && !strings.HasPrefix(id, "local:/") {
			return nil, fmt.Errorf("modèle local %s absent : lancez `kb model pull %s`", name, name)
		}
		return nil, err
	}
	return &Embedder{Model: id, fn: func(ctx context.Context, texts []string) ([][]float32, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return m.Embed(texts), nil
	}}, nil
}

// localModelDir résout un nom de modèle local en dossier, et donne
// l'identifiant enregistré avec les vecteurs.
func localModelDir(root, name string) (dir, id string, err error) {
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, name)
	}
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		abs, _ := filepath.Abs(path)
		return abs, "local:" + filepath.Base(abs), nil
	}
	if filepath.IsAbs(name) || strings.HasPrefix(name, ".") {
		return "", "", fmt.Errorf("dossier de modèle introuvable : %s", name)
	}
	dir, err = embed.Dir(name)
	return dir, "local:" + name, err
}

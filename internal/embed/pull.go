package embed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DefaultModel est le modèle local par défaut : multilingue (101 langues),
// 256 dimensions, distillé de BAAI/bge-m3, sous licence MIT.
const DefaultModel = "minishlab/potion-multilingual-128M"

// ModelsDir est le dossier des modèles téléchargés : KB_MODELS_DIR, sinon le
// cache de l'utilisateur (~/.cache/kblite/models sous Linux).
func ModelsDir() (string, error) {
	if d := os.Getenv("KB_MODELS_DIR"); d != "" {
		return d, nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "kblite", "models"), nil
}

// Dir renvoie le dossier local d'un modèle du Hub (« auteur/nom »).
func Dir(repo string) (string, error) {
	base, err := ModelsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, strings.ReplaceAll(repo, "/", "__")), nil
}

// hubURL : HF_ENDPOINT permet un miroir, comme les outils de Hugging Face.
func hubURL() string {
	if u := os.Getenv("HF_ENDPOINT"); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "https://huggingface.co"
}

// Pull télécharge un modèle du Hub dans son dossier local, puis vérifie
// qu'il se charge. Un fichier déjà présent n'est pas retéléchargé.
func Pull(ctx context.Context, repo string, progress io.Writer) (string, error) {
	if strings.Count(repo, "/") != 1 || strings.Contains(repo, "..") {
		return "", fmt.Errorf("modèle %q : forme auteur/nom attendue", repo)
	}
	dir, err := Dir(repo)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 30 * time.Minute}
	for _, f := range []string{"config.json", "tokenizer.json", "model.safetensors"} {
		dst := filepath.Join(dir, f)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		url := hubURL() + "/" + repo + "/resolve/main/" + f
		if err := download(ctx, client, url, dst, progress); err != nil {
			if f == "config.json" && errors.Is(err, errNotFound) {
				continue // facultatif
			}
			return "", fmt.Errorf("%s : %w", f, err)
		}
	}
	m, err := Load(dir)
	if err != nil {
		return "", fmt.Errorf("modèle téléchargé mais illisible : %w", err)
	}
	m.Close()
	return dir, nil
}

var errNotFound = errors.New("introuvable")

func download(ctx context.Context, c *http.Client, url, dst string, progress io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if tok := os.Getenv("HF_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d sur %s", res.StatusCode, url)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".dl-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	var r io.Reader = res.Body
	if progress != nil && res.ContentLength > 1<<20 {
		r = &progressReader{r: res.Body, total: res.ContentLength, name: filepath.Base(dst), w: progress}
	}
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if progress != nil && res.ContentLength > 1<<20 {
		fmt.Fprintln(progress)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

type progressReader struct {
	r     io.Reader
	n     int64
	total int64
	last  int64
	name  string
	w     io.Writer
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if pct := p.n * 100 / p.total; pct != p.last {
		p.last = pct
		fmt.Fprintf(p.w, "\r%s : %d %% de %d Mo", p.name, pct, p.total>>20)
	}
	return n, err
}

// Shared charge un modèle une seule fois par processus : en mode hébergé,
// toutes les bases qui l'utilisent partagent la même table.
func Shared(dir string) (*Model, error) {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if m, ok := shared[dir]; ok {
		return m, nil
	}
	m, err := Load(dir)
	if err != nil {
		return nil, err
	}
	shared[dir] = m
	return m, nil
}

var (
	sharedMu sync.Mutex
	shared   = map[string]*Model{}
)

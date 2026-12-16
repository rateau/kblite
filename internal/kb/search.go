package kb

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"
)

// Search combine la recherche par mots-clés (BM25) et, si un modèle
// d'embeddings est configuré, la recherche par le sens. Les deux classements
// sont fusionnés par RRF (reciprocal rank fusion) : une fiche bien placée dans
// les deux remonte en tête, sans avoir à comparer des scores incomparables.
//
// Si le service d'embeddings ne répond pas, la recherche continue en
// mots-clés seuls plutôt que d'échouer.
func (k *KB) Search(ctx context.Context, query string, f Filter, limit int) ([]Hit, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	kw, err := k.Store.Search(query, f, 50)
	if err != nil {
		return nil, err
	}
	if k.Embedder == nil || strings.TrimSpace(query) == "" {
		return cut(kw, limit), nil
	}

	k.syncVectorsQuiet(ctx)
	qv, err := k.Embedder.Embed(ctx, []string{query})
	if err != nil {
		log.Printf("recherche par le sens indisponible, mots-clés seuls : %v", err)
		return cut(kw, limit), nil
	}
	sem, err := k.Store.Nearest(k.Embedder.Model, qv[0], f, 50)
	if err != nil {
		return nil, err
	}

	const rrfK = 60
	score := map[string]float64{}
	byID := map[string]*Hit{}
	for i := range kw {
		score[kw[i].ID] += 1.0 / float64(rrfK+i+1)
		byID[kw[i].ID] = &kw[i]
	}
	for i, s := range sem {
		// La recherche par le sens renvoie toujours quelque chose, même hors
		// sujet. On écarte les fiches trouvées par le sens seul quand elles sont
		// nettement moins proches que la meilleure.
		if _, kwHit := byID[s.ID]; !kwHit && s.Similarity < 0.75*sem[0].Similarity {
			continue
		}
		score[s.ID] += 1.0 / float64(rrfK+i+1)
		if h, ok := byID[s.ID]; ok {
			h.Match, h.Similarity = "both", s.Similarity
			continue
		}
		byID[s.ID] = &Hit{ID: s.ID, Match: "semantic", Similarity: s.Similarity, Kind: kindOf(s.ID)}
	}

	ids := make([]string, 0, len(score))
	for id := range score {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(a, b int) bool {
		if score[ids[a]] != score[ids[b]] {
			return score[ids[a]] > score[ids[b]]
		}
		return ids[a] < ids[b]
	})

	hits := make([]Hit, 0, limit)
	for _, id := range ids {
		if len(hits) == limit {
			break
		}
		h := byID[id]
		if h.Title == "" { // trouvée par le sens seulement : on complète depuis l'index
			d, ok, err := k.Store.Get(id)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			h.Title, h.Tags, h.Snippet = d.Title, d.Tags, excerpt(d.Body, 200)
			h.SupersededBy = d.SupersededBy
		}
		hits = append(hits, *h)
	}
	return hits, nil
}

func cut(h []Hit, n int) []Hit {
	if h == nil {
		return []Hit{}
	}
	if len(h) > n {
		return h[:n]
	}
	return h
}

func excerpt(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// SyncVectors calcule les vecteurs des fiches nouvelles ou modifiées, par lots
// de 32. Ne fait rien si aucun modèle d'embeddings n'est configuré.
func (k *KB) SyncVectors(ctx context.Context) (int, error) {
	if k.Embedder == nil {
		return 0, nil
	}
	k.vecMu.Lock()
	defer k.vecMu.Unlock()
	return k.syncVectors(ctx)
}

func (k *KB) syncVectors(ctx context.Context) (int, error) {
	done := 0
	for {
		batch, err := k.Store.MissingVectors(k.Embedder.Model, 32)
		if err != nil || len(batch) == 0 {
			return done, err
		}
		texts := make([]string, len(batch))
		for i, p := range batch {
			texts[i] = p.Text
		}
		vecs, err := k.Embedder.Embed(ctx, texts)
		if err != nil {
			return done, err
		}
		if err := k.Store.PutVectors(k.Embedder.Model, batch, vecs); err != nil {
			return done, err
		}
		done += len(batch)
	}
}

// syncVectorsQuiet met les vecteurs à jour avant une recherche ou une
// proposition. Si un calcul est déjà en cours, on ne l'attend pas ; une
// erreur est journalisée sans bloquer l'appelant.
func (k *KB) syncVectorsQuiet(ctx context.Context) {
	if k.Embedder == nil || !k.vecMu.TryLock() {
		return
	}
	defer k.vecMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := k.syncVectors(ctx); err != nil {
		log.Printf("calcul des vecteurs : %v", err)
	}
}

package kb

import (
	"encoding/binary"
	"math"
	"time"
)

// Les vecteurs sont stockés dans SQLite (normalisés, float32) et chargés en
// mémoire par vecindex.go, qui les compare par force brute ou, au-delà d'un
// seuil, à travers un graphe HNSW.
//
// vectors_scan couvre ce que lit la mise à jour incrémentale de l'index en
// mémoire : sans lui, lire updated obligerait SQLite à parcourir le vecteur
// (6 Kio en 1 536 dimensions) de chaque ligne.
//
// vector_gen compte les écritures dans vectors, tenu à jour par des
// déclencheurs, donc aussi quand un autre processus écrit : savoir si l'index
// en mémoire est à jour coûte une seule lecture, au lieu de compter les
// vecteurs à chaque recherche (6 ms à 50 000).
const vectorSchema = `
CREATE TABLE IF NOT EXISTS vectors (
  id      TEXT PRIMARY KEY,
  model   TEXT NOT NULL,
  hash    TEXT NOT NULL,
  vec     BLOB NOT NULL,
  updated INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS vectors_scan ON vectors(model, updated, id, hash);
CREATE TABLE IF NOT EXISTS vector_graphs (
  model   TEXT PRIMARY KEY,
  updated INTEGER NOT NULL,
  data    BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS vector_gen (id INTEGER PRIMARY KEY CHECK (id = 1), gen INTEGER NOT NULL);
INSERT OR IGNORE INTO vector_gen VALUES (1, 0);
CREATE TRIGGER IF NOT EXISTS vectors_gen_insert AFTER INSERT ON vectors BEGIN UPDATE vector_gen SET gen = gen + 1; END;
CREATE TRIGGER IF NOT EXISTS vectors_gen_update AFTER UPDATE ON vectors BEGIN UPDATE vector_gen SET gen = gen + 1; END;
CREATE TRIGGER IF NOT EXISTS vectors_gen_delete AFTER DELETE ON vectors BEGIN UPDATE vector_gen SET gen = gen + 1; END;`

type pending struct {
	ID, Hash, Text string
}

// MissingVectors renvoie les fiches sans vecteur à jour pour ce modèle.
func (s *Store) MissingVectors(model string, limit int) ([]pending, error) {
	rows, err := s.db.Query(`
		SELECT d.id, d.hash, d.title, d.aliases, d.tags, d.body FROM docs d
		LEFT JOIN vectors v ON v.id = d.id AND v.model = ? AND v.hash = d.hash
		WHERE v.id IS NULL ORDER BY d.id LIMIT ?`, model, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pending
	for rows.Next() {
		var p pending
		var title, aliases, tags, body string
		if err := rows.Scan(&p.ID, &p.Hash, &title, &aliases, &tags, &body); err != nil {
			return nil, err
		}
		p.Text = embedText(title, aliases, tags, body)
		out = append(out, p)
	}
	return out, rows.Err()
}

// embedText est ce qui représente une fiche pour le modèle : la question, ses
// reformulations, ses tags et le début de la réponse.
func embedText(title, aliases, tags, body string) string {
	t := title + "\n" + aliases + "\n" + tags + "\n\n" + body
	if r := []rune(t); len(r) > 6000 {
		t = string(r[:6000])
	}
	return t
}

func (s *Store) PutVectors(model string, items []pending, vecs [][]float32) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixNano()
	for i, p := range items {
		_, err := tx.Exec(`INSERT INTO vectors (id, model, hash, vec, updated) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET model=excluded.model, hash=excluded.hash, vec=excluded.vec, updated=excluded.updated`,
			p.ID, model, p.Hash, encodeVec(normalize(vecs[i])), now)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func normalize(v []float32) []float32 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	if n == 0 {
		return v
	}
	inv := float32(1 / math.Sqrt(n))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

func encodeVec(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

func decodeVec(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

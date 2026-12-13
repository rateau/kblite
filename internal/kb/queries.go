package kb

import (
	"database/sql"
	"strings"
	"time"
)

// Journal des recherches : ce que les gens et les agents cherchent, pour
// mesurer la demande par sujet et repérer les questions sans réponse. Seul
// le texte est gardé, sans identité, et purgé après RetentionDays jours.
const queriesSchema = `
CREATE TABLE IF NOT EXISTS queries (
  id     INTEGER PRIMARY KEY,
  q      TEXT NOT NULL,
  source TEXT NOT NULL,
  at     INTEGER NOT NULL,
  hits   INTEGER NOT NULL,
  top_id TEXT NOT NULL,
  model  TEXT NOT NULL DEFAULT '',
  vec    BLOB
);
CREATE INDEX IF NOT EXISTS queries_at ON queries(at);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS topic_names (key TEXT PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS dismissed_gaps (key TEXT PRIMARY KEY, at INTEGER NOT NULL);`

// Sources d'une recherche enregistrée.
const (
	SourceAPI    = "api"
	SourceMCP    = "mcp"
	SourceCLI    = "cli"
	SourceTicket = "ticket" // question tirée d'un texte confié à l'agent
)

// LogQuery enregistre une recherche et son meilleur résultat. Une recherche
// identique de même source dans la minute n'est pas comptée deux fois (un
// agent qui relance, un humain qui revalide).
func (k *KB) LogQuery(q, source string, hits []Hit) {
	if !k.Cfg.Analysis.LogQueries {
		return
	}
	q = strings.TrimSpace(normalizeSpace(q))
	if len([]rune(q)) < 3 {
		return
	}
	if r := []rune(q); len(r) > 500 {
		q = string(r[:500])
	}
	top := ""
	if len(hits) > 0 {
		top = hits[0].ID
	}
	now := time.Now()
	var dup int
	k.Store.db.QueryRow(`SELECT count(*) FROM queries WHERE q = ? AND source = ? AND at > ?`,
		q, source, now.Add(-time.Minute).Unix()).Scan(&dup)
	if dup > 0 {
		return
	}
	k.Store.db.Exec(`INSERT INTO queries (q, source, at, hits, top_id) VALUES (?, ?, ?, ?, ?)`,
		q, source, now.Unix(), len(hits), top)
}

func (s *Store) purgeQueries(days int) error {
	if days <= 0 {
		return nil
	}
	_, err := s.db.Exec(`DELETE FROM queries WHERE at < ?`, time.Now().AddDate(0, 0, -days).Unix())
	return err
}

type loggedQuery struct {
	ID        int64
	Q, Source string
	At        time.Time
	Hits      int
	TopID     string
	Vec       []float32 // nil si pas encore calculé pour le modèle courant
}

func (s *Store) recentQueries(since time.Time, model string) ([]loggedQuery, error) {
	rows, err := s.db.Query(`SELECT id, q, source, at, hits, top_id, model, vec FROM queries WHERE at >= ? ORDER BY at`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []loggedQuery
	for rows.Next() {
		var lq loggedQuery
		var at int64
		var m string
		var vec []byte
		if err := rows.Scan(&lq.ID, &lq.Q, &lq.Source, &at, &lq.Hits, &lq.TopID, &m, &vec); err != nil {
			return nil, err
		}
		lq.At = time.Unix(at, 0)
		if model != "" && m == model && len(vec) > 0 {
			lq.Vec = decodeVec(vec)
		}
		out = append(out, lq)
	}
	return out, rows.Err()
}

func (s *Store) setQueryVectors(model string, ids []int64, vecs [][]float32) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, id := range ids {
		if _, err := tx.Exec(`UPDATE queries SET model = ?, vec = ? WHERE id = ?`, model, encodeVec(normalize(vecs[i])), id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) getMeta(key string) (string, bool) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	return v, err == nil
}

func (s *Store) setMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

func (s *Store) cachedTopicName(key string) (string, bool) {
	var v string
	err := s.db.QueryRow(`SELECT name FROM topic_names WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false
	}
	return v, err == nil
}

func (s *Store) cacheTopicName(key, name string) {
	s.db.Exec(`INSERT INTO topic_names (key, name) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET name = excluded.name`, key, name)
}

func (s *Store) dismissedGaps() map[string]bool {
	out := map[string]bool{}
	rows, err := s.db.Query(`SELECT key FROM dismissed_gaps`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		if rows.Scan(&k) == nil {
			out[k] = true
		}
	}
	return out
}

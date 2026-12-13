// Package embed calcule des embeddings dans le binaire, sans service
// externe, avec un modèle statique Model2Vec (MinishLab) : chaque token a un
// vecteur précalculé, le vecteur d'un texte est la moyenne de ceux de ses
// tokens. Une fiche de 500 caractères s'encode en moins d'un dixième de
// milliseconde sur un seul cœur, sans réseau ni GPU.
//
// Le calcul reproduit celui de la bibliothèque de référence (model2vec,
// moteur model2vec-rs) : texte tronqué à max_length × longueur médiane des
// tokens en caractères, tokens tronqués à max_length, token inconnu ignoré,
// poids par token et table de correspondance (modèles à vocabulaire
// quantifié) appliqués, moyenne, puis normalisation.
package embed

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"unicode/utf8"
)

const defaultMaxLength = 512

type Model struct {
	Dim       int
	tok       *Tokenizer
	table     tensor // [lignes × Dim]
	rows      int
	weights   []float32 // poids par token, ou nil
	mapping   []int     // token → ligne, ou nil
	unk       int
	maxLength int // 0 : pas de troncature
	maxChars  int
	normalize bool
	release   func() error
}

// addRow ajoute w × la ligne row de la table à sum, en décodant la ligne
// selon son type une fois pour toutes.
func (m *Model) addRow(sum []float32, row int, w float32) {
	off := row * m.Dim
	b := m.table.data
	switch m.table.dtype {
	case "F32":
		b = b[4*off : 4*(off+m.Dim)]
		for d := range sum {
			sum[d] += math.Float32frombits(binary.LittleEndian.Uint32(b[4*d:])) * w
		}
	case "I8":
		b = b[off : off+m.Dim]
		for d := range sum {
			sum[d] += float32(int8(b[d])) * w
		}
	default:
		for d := range sum {
			sum[d] += m.table.float(off+d) * w
		}
	}
}

// Load charge un modèle Model2Vec depuis son dossier : model.safetensors,
// tokenizer.json et config.json (ou la disposition sentence-transformers,
// avec le sous-dossier 0_StaticEmbedding).
func Load(dir string) (*Model, error) {
	base := dir
	if _, err := os.Stat(filepath.Join(dir, "model.safetensors")); err != nil {
		if _, err2 := os.Stat(filepath.Join(dir, "0_StaticEmbedding", "model.safetensors")); err2 == nil {
			base = filepath.Join(dir, "0_StaticEmbedding")
		} else {
			return nil, fmt.Errorf("modèle introuvable dans %s : model.safetensors absent", dir)
		}
	}
	tokData, err := os.ReadFile(filepath.Join(base, "tokenizer.json"))
	if err != nil {
		return nil, err
	}
	tok, err := loadTokenizer(tokData)
	if err != nil {
		return nil, err
	}
	cfg := map[string]json.RawMessage{}
	if data, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("config.json : %w", err)
		}
	}
	m := &Model{tok: tok, unk: tok.unkID, normalize: true, maxLength: defaultMaxLength}
	if raw, ok := cfg["normalize"]; ok {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			m.normalize = b
		}
	}
	if raw, ok := cfg["max_length"]; ok {
		if string(raw) == "null" {
			m.maxLength = 0
		} else if err := json.Unmarshal(raw, &m.maxLength); err != nil || m.maxLength < 0 {
			return nil, fmt.Errorf("config.json : max_length invalide : %s", raw)
		}
	}
	m.maxChars = m.maxLength * medianLen(tok.vocab)

	data, release, err := mapFile(filepath.Join(base, "model.safetensors"))
	if err != nil {
		return nil, err
	}
	m.release = release
	fail := func(err error) (*Model, error) {
		release()
		return nil, err
	}
	tensors, err := parseSafetensors(data)
	if err != nil {
		return fail(err)
	}
	var ok bool
	for _, name := range []string{"embeddings", "0", "embedding.weight"} {
		if m.table, ok = tensors[name]; ok {
			break
		}
	}
	if !ok || len(m.table.shape) != 2 {
		return fail(errors.New("model.safetensors : table des embeddings absente ou pas en 2 dimensions"))
	}
	switch m.table.dtype {
	case "F32", "F16", "BF16", "I8":
	default:
		return fail(fmt.Errorf("model.safetensors : type %s non pris en charge", m.table.dtype))
	}
	m.rows, m.Dim = m.table.shape[0], m.table.shape[1]
	if w, ok := tensors["weights"]; ok {
		m.weights = make([]float32, w.len())
		for i := range m.weights {
			m.weights[i] = w.float(i)
		}
	}
	if mp, ok := tensors["mapping"]; ok {
		m.mapping = make([]int, mp.len())
		for i := range m.mapping {
			if m.mapping[i], err = mp.int(i); err != nil {
				return fail(err)
			}
			if m.mapping[i] < 0 || m.mapping[i] >= m.rows {
				return fail(errors.New("model.safetensors : table de correspondance hors limites"))
			}
		}
	} else if len(tok.vocab) > m.rows {
		return fail(fmt.Errorf("model.safetensors : %d lignes pour %d tokens", m.rows, len(tok.vocab)))
	}
	return m, nil
}

// medianLen : longueur médiane des tokens en caractères, arrondie à l'entier
// inférieur, comme model2vec.
func medianLen(vocab []string) int {
	if len(vocab) == 0 {
		return 1
	}
	ls := make([]int, len(vocab))
	for i, t := range vocab {
		ls[i] = utf8.RuneCountInString(t)
	}
	sort.Ints(ls)
	mid := len(ls) / 2
	if len(ls)%2 == 1 {
		return ls[mid]
	}
	return (ls[mid-1] + ls[mid]) / 2
}

func (m *Model) Close() error {
	if m.release == nil {
		return nil
	}
	err := m.release()
	m.release = nil
	return err
}

// Tokenize renvoie les tokens retenus pour text : texte et tokens tronqués,
// token inconnu retiré.
func (m *Model) Tokenize(text string) []int {
	if m.maxLength > 0 {
		n := 0
		for i := range text {
			if n == m.maxChars {
				text = text[:i]
				break
			}
			n++
		}
	}
	ids := m.tok.Encode(text)
	if m.maxLength > 0 && len(ids) > m.maxLength {
		ids = ids[:m.maxLength]
	}
	out := ids[:0]
	for _, id := range ids {
		if id != m.unk {
			out = append(out, id)
		}
	}
	return out
}

// Embed calcule le vecteur de chaque texte. Un texte sans token connu donne
// un vecteur nul.
func (m *Model) Embed(texts []string) [][]float32 {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = m.embedOne(t)
	}
	return out
}

func (m *Model) embedOne(text string) []float32 {
	sum := make([]float32, m.Dim)
	ids := m.Tokenize(text)
	cnt := 0
	for _, id := range ids {
		row := id
		if m.mapping != nil {
			if id < len(m.mapping) {
				row = m.mapping[id]
			}
		}
		if row < 0 || row >= m.rows {
			continue
		}
		w := float32(1)
		if m.weights != nil && id < len(m.weights) {
			w = m.weights[id]
		}
		m.addRow(sum, row, w)
		cnt++
	}
	denom := float32(max(cnt, 1))
	if !m.normalize {
		for d := range sum {
			sum[d] /= denom
		}
		return sum
	}
	var sq float32
	for d := range sum {
		sum[d] /= denom
		sq += sum[d] * sum[d]
	}
	n := float32(math.Sqrt(float64(sq)))
	if n < 1e-12 {
		n = 1e-12
	}
	for d := range sum {
		sum[d] /= n
	}
	return sum
}

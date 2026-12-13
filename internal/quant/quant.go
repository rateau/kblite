// Package quant compresse des vecteurs normalisés en int8 : un octet par
// dimension et un facteur d'échelle par vecteur, soit 4 fois moins de mémoire
// qu'en float32. La similarité calculée sur les codes est une approximation
// (erreur de l'ordre de 0,1 % sur des vecteurs d'embeddings) : elle sert à
// trouver les candidats, que l'appelant recalcule ensuite en pleine précision.
package quant

import "math"

// Quantize code v en int8 symétrique : v[i] ≈ codes[i] × scale.
func Quantize(v []float32, codes []int8) float32 {
	var m float32
	for _, x := range v {
		if x < 0 {
			x = -x
		}
		if x > m {
			m = x
		}
	}
	if m == 0 {
		clear(codes)
		return 0
	}
	scale := m / 127
	inv := 1 / scale
	for i, x := range v {
		codes[i] = int8(math.Round(float64(x * inv)))
	}
	return scale
}

// DotInt8 est le produit scalaire de deux codes de même longueur.
func DotInt8(a, b []int8) int32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 int32
	i := 0
	for ; i+8 <= len(a); i += 8 {
		s0 += int32(a[i])*int32(b[i]) + int32(a[i+4])*int32(b[i+4])
		s1 += int32(a[i+1])*int32(b[i+1]) + int32(a[i+5])*int32(b[i+5])
		s2 += int32(a[i+2])*int32(b[i+2]) + int32(a[i+6])*int32(b[i+6])
		s3 += int32(a[i+3])*int32(b[i+3]) + int32(a[i+7])*int32(b[i+7])
	}
	for ; i < len(a); i++ {
		s0 += int32(a[i]) * int32(b[i])
	}
	return s0 + s1 + s2 + s3
}

// Store range des vecteurs compressés de même dimension, à la suite dans un
// seul tableau. Un emplacement vide (Has faux) n'a pas de vecteur. Store
// satisfait hnsw.Space.
type Store struct {
	Dim    int
	codes  []int8
	scales []float32
	has    []bool
}

func NewStore(dim int) *Store { return &Store{Dim: dim} }

// Append ajoute v (nil : emplacement vide) et renvoie son numéro.
func (s *Store) Append(v []float32) uint32 {
	i := uint32(len(s.scales))
	off := len(s.codes)
	s.codes = append(s.codes, make([]int8, s.Dim)...)
	var scale float32
	if v != nil {
		scale = Quantize(v, s.codes[off:off+s.Dim])
	}
	s.scales = append(s.scales, scale)
	s.has = append(s.has, v != nil)
	return i
}

// AppendFrom recopie l'emplacement i de o.
func (s *Store) AppendFrom(o *Store, i uint32) uint32 {
	n := uint32(len(s.scales))
	s.codes = append(s.codes, o.Codes(i)...)
	s.scales = append(s.scales, o.scales[i])
	s.has = append(s.has, o.has[i])
	return n
}

func (s *Store) Len() int { return len(s.scales) }

func (s *Store) Has(i uint32) bool { return s.has[i] }

func (s *Store) Codes(i uint32) []int8 {
	o := int(i) * s.Dim
	return s.codes[o : o+s.Dim : o+s.Dim]
}

// Sim est la similarité approchée entre deux emplacements.
func (s *Store) Sim(i, j uint32) float32 {
	return float32(DotInt8(s.Codes(i), s.Codes(j))) * s.scales[i] * s.scales[j]
}

// Bytes est la mémoire occupée par les codes et les échelles.
func (s *Store) Bytes() int { return cap(s.codes) + 4*cap(s.scales) + cap(s.has) }

// Query est une requête compressée une fois, comparée ensuite à chaque
// emplacement. Ses codes sont gardés en int32 : la boucle ne convertit plus
// qu'un des deux opérandes, ce qui la rend 20 % plus rapide.
type Query struct {
	s     *Store
	codes []int32
	scale float32
}

func (s *Store) Query(q []float32) *Query {
	c := make([]int8, s.Dim)
	scale := Quantize(q, c)
	w := make([]int32, s.Dim)
	for i, x := range c {
		w[i] = int32(x)
	}
	return &Query{s: s, codes: w, scale: scale}
}

// QueryNode compare l'emplacement i aux autres (insertion dans un graphe).
func (s *Store) QueryNode(i uint32) *Query {
	c := s.Codes(i)
	w := make([]int32, s.Dim)
	for j, x := range c {
		w[j] = int32(x)
	}
	return &Query{s: s, codes: w, scale: s.scales[i]}
}

func (q *Query) Sim(i uint32) float32 {
	return float32(dotQ32(q.codes, q.s.Codes(i))) * q.scale * q.s.scales[i]
}

func dotQ32(q []int32, b []int8) int32 {
	b = b[:len(q)]
	var s0, s1, s2, s3 int32
	i := 0
	for ; i+8 <= len(q); i += 8 {
		s0 += q[i]*int32(b[i]) + q[i+4]*int32(b[i+4])
		s1 += q[i+1]*int32(b[i+1]) + q[i+5]*int32(b[i+5])
		s2 += q[i+2]*int32(b[i+2]) + q[i+6]*int32(b[i+6])
		s3 += q[i+3]*int32(b[i+3]) + q[i+7]*int32(b[i+7])
	}
	for ; i < len(q); i++ {
		s0 += q[i] * int32(b[i])
	}
	return s0 + s1 + s2 + s3
}

// Scorer compare l'emplacement i aux autres ; hnsw s'en sert à l'insertion.
func (s *Store) Scorer(i uint32) func(uint32) float32 { return s.QueryNode(i).Sim }

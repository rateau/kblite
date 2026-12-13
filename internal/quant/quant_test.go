package quant

import (
	"math"
	"math/rand/v2"
	"testing"
)

func randUnit(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	var n float64
	for i := range v {
		x := r.NormFloat64()
		v[i] = float32(x)
		n += x * x
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(n))
	}
	return v
}

func dot(a, b []float32) (s float32) {
	for i := range a {
		s += a[i] * b[i]
	}
	return
}

func TestError(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	for _, dim := range []int{64, 256, 1536} {
		s := NewStore(dim)
		vs := make([][]float32, 200)
		for i := range vs {
			vs[i] = randUnit(r, dim)
			s.Append(vs[i])
		}
		var worst float64
		for i := 0; i < 200; i += 7 {
			q := s.Query(vs[i])
			for j := range vs {
				e := math.Abs(float64(q.Sim(uint32(j)) - dot(vs[i], vs[j])))
				worst = max(worst, e)
				if d := math.Abs(float64(s.Sim(uint32(i), uint32(j)) - dot(vs[i], vs[j]))); d > worst {
					worst = d
				}
			}
		}
		t.Logf("dimension %d : erreur maximale %.5f", dim, worst)
		if worst > 0.02 {
			t.Fatalf("erreur trop grande : %.4f", worst)
		}
	}
	s := NewStore(4)
	s.Append(nil)
	s.Append([]float32{0, 0, 0, 0})
	if s.Has(0) || !s.Has(1) || s.Sim(1, 1) != 0 {
		t.Fatal("emplacements vides ou nuls")
	}
}

func BenchmarkDotInt8_1536(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 1))
	s := NewStore(1536)
	s.Append(randUnit(r, 1536))
	s.Append(randUnit(r, 1536))
	for b.Loop() {
		s.Sim(0, 1)
	}
}

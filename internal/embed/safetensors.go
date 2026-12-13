package embed

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// tensor est un tableau lu dans un fichier safetensors, laissé dans son
// format d'origine : les valeurs sont décodées à la lecture d'une ligne.
type tensor struct {
	dtype string
	shape []int
	data  []byte
}

// parseSafetensors lit l'en-tête d'un fichier safetensors : 8 octets de
// longueur, un objet JSON qui décrit chaque tenseur, puis les données.
func parseSafetensors(b []byte) (map[string]tensor, error) {
	if len(b) < 8 {
		return nil, errors.New("safetensors : fichier trop court")
	}
	n := binary.LittleEndian.Uint64(b)
	if n > uint64(len(b)-8) || n > 100<<20 {
		return nil, errors.New("safetensors : en-tête invalide")
	}
	var head map[string]json.RawMessage
	if err := json.Unmarshal(b[8:8+n], &head); err != nil {
		return nil, fmt.Errorf("safetensors : %w", err)
	}
	data := b[8+n:]
	out := map[string]tensor{}
	for name, raw := range head {
		if name == "__metadata__" {
			continue
		}
		var t struct {
			Dtype   string `json:"dtype"`
			Shape   []int  `json:"shape"`
			Offsets [2]int `json:"data_offsets"`
		}
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, fmt.Errorf("safetensors : %s : %w", name, err)
		}
		if t.Offsets[0] < 0 || t.Offsets[1] < t.Offsets[0] || t.Offsets[1] > len(data) {
			return nil, fmt.Errorf("safetensors : %s hors du fichier", name)
		}
		count := 1
		for _, d := range t.Shape {
			count *= d
		}
		if size := dtypeSize(t.Dtype); size == 0 || count*size != t.Offsets[1]-t.Offsets[0] {
			return nil, fmt.Errorf("safetensors : %s : type %s ou taille incohérents", name, t.Dtype)
		}
		out[name] = tensor{dtype: t.Dtype, shape: t.Shape, data: data[t.Offsets[0]:t.Offsets[1]]}
	}
	return out, nil
}

func dtypeSize(d string) int {
	switch d {
	case "F64", "I64":
		return 8
	case "F32", "I32":
		return 4
	case "F16", "BF16":
		return 2
	case "I8", "U8":
		return 1
	}
	return 0
}

// float lit la valeur i d'un tenseur flottant ou entier.
func (t tensor) float(i int) float32 {
	b := t.data
	switch t.dtype {
	case "F32":
		return math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	case "F16":
		return f16(binary.LittleEndian.Uint16(b[2*i:]))
	case "BF16":
		return math.Float32frombits(uint32(binary.LittleEndian.Uint16(b[2*i:])) << 16)
	case "F64":
		return float32(math.Float64frombits(binary.LittleEndian.Uint64(b[8*i:])))
	case "I8":
		return float32(int8(b[i]))
	case "U8":
		return float32(b[i])
	case "I32":
		return float32(int32(binary.LittleEndian.Uint32(b[4*i:])))
	case "I64":
		return float32(int64(binary.LittleEndian.Uint64(b[8*i:])))
	}
	return 0
}

// int lit la valeur entière i (table de correspondance des tokens).
func (t tensor) int(i int) (int, error) {
	b := t.data
	switch t.dtype {
	case "I32":
		return int(int32(binary.LittleEndian.Uint32(b[4*i:]))), nil
	case "I64":
		return int(int64(binary.LittleEndian.Uint64(b[8*i:]))), nil
	}
	return 0, fmt.Errorf("type de table de correspondance non pris en charge : %s", t.dtype)
}

func (t tensor) len() int { return len(t.data) / dtypeSize(t.dtype) }

// f16 convertit un flottant demi-précision IEEE 754.
func f16(h uint16) float32 {
	sign := uint32(h>>15) << 31
	exp := uint32(h>>10) & 0x1f
	frac := uint32(h) & 0x3ff
	switch {
	case exp == 0 && frac == 0:
		return math.Float32frombits(sign)
	case exp == 0: // dénormalisé : frac × 2⁻²⁴
		v := float32(frac) / (1 << 24)
		if sign != 0 {
			v = -v
		}
		return v
	case exp == 0x1f:
		return math.Float32frombits(sign | 0xff<<23 | frac<<13)
	}
	return math.Float32frombits(sign | (exp+112)<<23 | frac<<13)
}

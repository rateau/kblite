package kb

import (
	"crypto/rand"
	"fmt"
	"strings"
)

// Identifiant d'une base, court et dictable, pensé pour servir de
// sous-domaine : k7m2-9qdx-h4fn.kblite.ai.
//
// 12 caractères tirés de l'alphabet base32 de Crockford en minuscules
// (chiffres et lettres sans i, l, o, u), soit 60 bits aléatoires : environ
// un milliard de milliards de valeurs. Un UUID4 en fait 36 caractères pour
// 122 bits, ce qui est bien plus qu'il n'en faut ici : l'identifiant dit
// quelle base, c'est le token qui dit qui a le droit d'y accéder.
const (
	baseIDAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	baseIDLen      = 12
	baseIDGroup    = 4
)

// NewBaseID renvoie un identifiant aléatoire au format "k7m2-9qdx-h4fn".
func NewBaseID() string {
	var raw [baseIDLen]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err) // crypto/rand ne renvoie pas d'erreur sur les systèmes pris en charge
	}
	var b strings.Builder
	for i, v := range raw {
		if i > 0 && i%baseIDGroup == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(baseIDAlphabet[v&31]) // 256 est un multiple de 32 : tirage uniforme
	}
	return b.String()
}

// ParseBaseID accepte un identifiant tapé ou dicté à peu près ("K7M2 9QDX H4FN",
// "k7m29qdxh4fn", "k7mz-9qdx-h4fn" avec un o pour un zéro…) et renvoie sa forme
// canonique. Comme dans Crockford, o se lit 0, et i ou l se lisent 1.
func ParseBaseID(s string) (string, error) {
	var clean []byte
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r == '-' || r == ' ':
			continue
		case r == 'o':
			r = '0'
		case r == 'i' || r == 'l':
			r = '1'
		}
		if r > 127 || strings.IndexByte(baseIDAlphabet, byte(r)) < 0 {
			return "", fmt.Errorf("%w : identifiant de base %q", ErrInvalid, s)
		}
		clean = append(clean, byte(r))
	}
	if len(clean) != baseIDLen {
		return "", fmt.Errorf("%w : identifiant de base %q (%d caractères attendus)", ErrInvalid, s, baseIDLen)
	}
	var b strings.Builder
	for i, c := range clean {
		if i > 0 && i%baseIDGroup == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(c)
	}
	return b.String(), nil
}

// Package vault chiffre une base kblite au repos.
//
// Une base chiffrée a une clé de données (32 octets aléatoires) qui chiffre
// ses fichiers et son index. Cette clé n'est jamais écrite en clair : elle est
// enveloppée pour chaque destinataire autorisé avec HPKE (RFC 9180), dans la
// suite post-quantique hybride ML-KEM-768 + X25519 (X-Wing), HKDF-SHA256 et
// AES-256-GCM, telle que l'implémente la bibliothèque standard de Go.
//
// Un destinataire est une identité : une paire de clés dont la partie
// secrète vit hors de la base (fichier ~/.config/kb/…, variable
// d'environnement, gestionnaire de secrets). Les clés enveloppées vivent
// dans le trousseau kb.keys, à la racine de la base.
//
// Le chiffrement des données est symétrique, avec des clés de 256 bits : il
// résiste aux ordinateurs quantiques. La partie post-quantique est
// l'enveloppement des clés, qui est la cible des attaques quantiques.
package vault

import (
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	secretPrefix = "kbsec1"
	publicPrefix = "kbpub1"
)

var (
	kem  = hpke.MLKEM768X25519()
	kdf  = hpke.HKDFSHA256()
	aead = hpke.AES256GCM()
	b64  = base64.RawURLEncoding
)

// Identity est une clé privée capable d'ouvrir les clés de données qui lui
// ont été enveloppées.
type Identity struct {
	priv hpke.PrivateKey
}

// Recipient est la clé publique correspondante : on peut lui envelopper une
// clé de données sans pouvoir la rouvrir.
type Recipient struct {
	pub hpke.PublicKey
}

// GenerateIdentity tire une nouvelle identité au hasard.
func GenerateIdentity() (*Identity, error) {
	priv, err := kem.GenerateKey()
	if err != nil {
		return nil, err
	}
	return &Identity{priv: priv}, nil
}

// String renvoie la forme secrète de l'identité (kbsec1…).
func (id *Identity) String() string {
	b, err := id.priv.Bytes()
	if err != nil {
		panic(err) // une clé X-Wing se sérialise toujours
	}
	return secretPrefix + b64.EncodeToString(b)
}

// Recipient renvoie la clé publique de l'identité.
func (id *Identity) Recipient() Recipient {
	return Recipient{pub: id.priv.PublicKey()}
}

// ParseIdentity lit une identité kbsec1…
func ParseIdentity(s string) (*Identity, error) {
	s = strings.TrimSpace(s)
	raw, ok := strings.CutPrefix(s, secretPrefix)
	if !ok {
		return nil, errors.New("identité invalide : elle doit commencer par " + secretPrefix)
	}
	b, err := b64.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("identité invalide : %w", err)
	}
	priv, err := kem.NewPrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("identité invalide : %w", err)
	}
	return &Identity{priv: priv}, nil
}

// String renvoie la clé publique sous forme texte (kbpub1…).
func (r Recipient) String() string {
	return publicPrefix + b64.EncodeToString(r.pub.Bytes())
}

// Fingerprint est un court identifiant de la clé publique, sans secret.
func (r Recipient) Fingerprint() string {
	sum := sha256.Sum256(r.pub.Bytes())
	return hex.EncodeToString(sum[:8])
}

// ParseRecipient lit une clé publique kbpub1…
func ParseRecipient(s string) (Recipient, error) {
	s = strings.TrimSpace(s)
	raw, ok := strings.CutPrefix(s, publicPrefix)
	if !ok {
		return Recipient{}, errors.New("clé publique invalide : elle doit commencer par " + publicPrefix)
	}
	b, err := b64.DecodeString(raw)
	if err != nil {
		return Recipient{}, fmt.Errorf("clé publique invalide : %w", err)
	}
	pub, err := kem.NewPublicKey(b)
	if err != nil {
		return Recipient{}, fmt.Errorf("clé publique invalide : %w", err)
	}
	return Recipient{pub: pub}, nil
}

// IdentityFile renvoie le contenu d'un fichier d'identité : deux lignes de
// commentaire, puis la clé secrète.
func (id *Identity) IdentityFile(comment string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# identité kblite, créée le %s", time.Now().UTC().Format("2006-01-02"))
	if comment != "" {
		fmt.Fprintf(&b, " pour %s", comment)
	}
	b.WriteString("\n# NE PAS PARTAGER. Sans ce fichier, les bases qui en dépendent sont illisibles.\n")
	fmt.Fprintf(&b, "# clé publique (empreinte %s) :\n# %s\n", id.Recipient().Fingerprint(), id.Recipient())
	b.WriteString(id.String() + "\n")
	return []byte(b.String())
}

// ParseIdentities lit toutes les identités d'un texte (lignes kbsec1…,
// commentaires et lignes vides ignorés).
func ParseIdentities(text string) ([]*Identity, error) {
	var ids []*Identity
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		id, err := ParseIdentity(line)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("aucune identité kbsec1 trouvée")
	}
	return ids, nil
}

// ReadIdentityFile lit un fichier d'identité. Il refuse un fichier lisible
// par d'autres utilisateurs, comme le fait ssh pour ses clés.
func ReadIdentityFile(path string) ([]*Identity, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 && !windows {
		return nil, fmt.Errorf("%s est lisible par d'autres utilisateurs : chmod 600 %s", path, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	ids, err := ParseIdentities(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s : %w", path, err)
	}
	return ids, nil
}

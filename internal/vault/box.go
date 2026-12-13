package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

const windows = runtime.GOOS == "windows"

// Format d'un fichier chiffré :
//
//	magic (5 octets : 00 'K' 'B' 'E' 01)
//	id de la clé de données (8 octets)
//	sel (32 octets aléatoires)
//	AES-256-GCM(clé = HKDF-SHA256(clé de données, sel, "kblite/file/v1"), nonce nul)
//
// Chaque fichier a sa propre clé, dérivée d'un sel aléatoire de 256 bits : le
// nonce nul ne sert donc jamais deux fois avec la même clé. L'en-tête est
// authentifié avec le contenu. Un fichier en clair ne commence jamais par un
// octet nul, ce qui permet de reconnaître les deux sans ambiguïté.
var magic = []byte{0, 'K', 'B', 'E', 1}

const (
	keyIDLen  = 8
	saltLen   = 32
	headerLen = 5 + keyIDLen + saltLen
)

var (
	ErrNotEncrypted = errors.New("la base n'est pas chiffrée")
	ErrTampered     = errors.New("fichier chiffré endommagé ou falsifié")
)

// Box lit et écrit les fichiers d'une base. Sans clé (base en clair), elle
// lit et écrit le texte tel quel. Avec, elle chiffre tout ce qu'elle écrit,
// et sait lire les fichiers chiffrés avec n'importe quelle clé connue ainsi
// que les fichiers encore en clair (migration en cours, fichier déposé à la
// main).
type Box struct {
	keys map[string]*Key
	cur  *Key
}

func newBox(keys map[string]*Key, cur *Key) *Box { return &Box{keys: keys, cur: cur} }

// Plain renvoie une boîte sans chiffrement.
func Plain() *Box { return &Box{keys: map[string]*Key{}} }

func (b *Box) Encrypted() bool { return b != nil && b.cur != nil }

// CurrentKeyID est l'identifiant de la clé avec laquelle la boîte chiffre.
func (b *Box) CurrentKeyID() string {
	if !b.Encrypted() {
		return ""
	}
	return b.cur.ID
}

// IsSealed dit si des octets sont un fichier chiffré par kblite.
func IsSealed(data []byte) bool { return bytes.HasPrefix(data, magic) }

// SealedKeyID renvoie la clé qui a chiffré un fichier, ou "" s'il est en clair.
func SealedKeyID(data []byte) string {
	if !IsSealed(data) || len(data) < headerLen {
		return ""
	}
	return hex.EncodeToString(data[5 : 5+keyIDLen])
}

func fileAEAD(k *Key, salt []byte) (cipher.AEAD, error) {
	fk, err := hkdf.Key(sha256.New, k.secret, salt, "kblite/file/v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(fk)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal chiffre avec la clé courante, ou rend le texte tel quel sans clé.
func (b *Box) Seal(plain []byte) ([]byte, error) {
	if !b.Encrypted() {
		return plain, nil
	}
	header := make([]byte, headerLen)
	copy(header, magic)
	id, _ := hex.DecodeString(b.cur.ID)
	copy(header[5:], id)
	if _, err := rand.Read(header[5+keyIDLen:]); err != nil {
		return nil, err
	}
	g, err := fileAEAD(b.cur, header[5+keyIDLen:])
	if err != nil {
		return nil, err
	}
	out := make([]byte, headerLen, headerLen+len(plain)+g.Overhead())
	copy(out, header)
	return g.Seal(out, make([]byte, g.NonceSize()), plain, header), nil
}

// Open déchiffre un fichier chiffré, ou rend tel quel un fichier en clair.
func (b *Box) Open(data []byte) ([]byte, error) {
	if !IsSealed(data) {
		return data, nil
	}
	if len(data) < headerLen {
		return nil, ErrTampered
	}
	id := SealedKeyID(data)
	var k *Key
	if b != nil {
		k = b.keys[id]
	}
	if k == nil {
		if !b.Encrypted() {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("fichier chiffré avec une clé inconnue de ce trousseau (%s)", id)
	}
	header := data[:headerLen]
	g, err := fileAEAD(k, header[5+keyIDLen:])
	if err != nil {
		return nil, err
	}
	plain, err := g.Open(nil, make([]byte, g.NonceSize()), data[headerLen:], header)
	if err != nil {
		return nil, ErrTampered
	}
	return plain, nil
}

// ReadFile lit et, si besoin, déchiffre un fichier.
func (b *Box) ReadFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	plain, err := b.Open(data)
	if err != nil {
		return nil, fmt.Errorf("%s : %w", path, err)
	}
	return plain, nil
}

// WriteFile chiffre (si la base l'est) et écrit un fichier de façon atomique.
func (b *Box) WriteFile(path string, plain []byte, perm os.FileMode) error {
	data, err := b.Seal(plain)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, data, perm)
}

// DatabaseKey dérive la clé de chiffrement des pages de l'index pour la clé
// de données id. Elle est distincte de toutes les clés de fichiers.
func (b *Box) DatabaseKey(id string) ([]byte, error) {
	if b == nil || b.keys[id] == nil {
		return nil, ErrLocked
	}
	return hkdf.Key(sha256.New, b.keys[id].secret, nil, "kblite/sqlite-pages/v1", 32)
}

// WriteFileAtomic écrit dans un fichier temporaire du même dossier, le
// synchronise, puis le renomme : un arrêt brutal laisse l'ancien fichier ou
// le nouveau, jamais un fichier à moitié écrit.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".kbtmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // sans effet une fois renommé
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync() // persiste le renommage ; sans effet ni erreur utile sous Windows
		d.Close()
	}
	return nil
}

// KeyIDs liste les clés de données que la boîte sait lire, la courante en premier.
func (b *Box) KeyIDs() []string {
	if !b.Encrypted() {
		return nil
	}
	ids := []string{b.cur.ID}
	for id := range b.keys {
		if id != b.cur.ID {
			ids = append(ids, id)
		}
	}
	return ids
}

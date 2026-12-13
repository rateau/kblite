package vault

import (
	"crypto/hpke"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"
)

// KeyringFile est le nom du trousseau à la racine d'une base chiffrée. Sa
// présence suffit à dire que la base est chiffrée.
const KeyringFile = "kb.keys"

var ErrLocked = errors.New("base chiffrée : aucune identité disponible ne peut l'ouvrir " +
	"(KB_IDENTITY, KB_IDENTITY_KEY, ou le fichier d'identité par défaut)")

// Keyring est le contenu de kb.keys : les clés de données de la base, chacune
// enveloppée pour chaque destinataire. Il n'y en a qu'une, sauf pendant une
// rotation, où l'ancienne reste lisible jusqu'à ce que tout soit rechiffré.
type Keyring struct {
	Version int    `json:"version"`
	Suite   string `json:"suite"`
	// DBKey est la clé qui chiffre l'index (kb.db). Elle ne change qu'une fois
	// l'index entièrement reconstruit avec la nouvelle clé.
	DBKey string     `json:"db_key"`
	Keys  []KeyEntry `json:"keys"` // la dernière est la clé courante
}

type KeyEntry struct {
	ID      string   `json:"id"`
	Created string   `json:"created"`
	Wrapped []Stanza `json:"wrapped"`
}

// Stanza est une clé de données enveloppée pour un destinataire.
type Stanza struct {
	Recipient   string `json:"recipient"` // clé publique, pour réenvelopper lors d'une rotation
	Fingerprint string `json:"fingerprint"`
	Label       string `json:"label,omitempty"`
	Added       string `json:"added"`
	Sealed      string `json:"sealed"` // sortie de HPKE : clé encapsulée suivie du chiffré
}

const suiteName = "HPKE MLKEM768-X25519 HKDF-SHA256 AES-256-GCM"

// Key est une clé de données en clair, en mémoire seulement.
type Key struct {
	ID     string
	secret []byte
}

func newKey() (*Key, error) {
	k := &Key{secret: make([]byte, 32)}
	id := make([]byte, keyIDLen)
	if _, err := rand.Read(k.secret); err != nil {
		return nil, err
	}
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	k.ID = hex.EncodeToString(id)
	return k, nil
}

func info(keyID string) []byte { return []byte("kblite/dek/v1/" + keyID) }

func wrap(k *Key, r Recipient, label string) (Stanza, error) {
	sealed, err := hpke.Seal(r.pub, kdf, aead, info(k.ID), k.secret)
	if err != nil {
		return Stanza{}, err
	}
	return Stanza{
		Recipient: r.String(), Fingerprint: r.Fingerprint(), Label: label,
		Added: time.Now().UTC().Format(time.RFC3339), Sealed: base64.StdEncoding.EncodeToString(sealed),
	}, nil
}

// NewKeyring crée un trousseau avec une clé de données neuve, enveloppée pour r.
func NewKeyring(r Recipient, label string) (*Keyring, *Box, error) {
	k, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	st, err := wrap(k, r, label)
	if err != nil {
		return nil, nil, err
	}
	kr := &Keyring{Version: 1, Suite: suiteName, DBKey: k.ID, Keys: []KeyEntry{{
		ID: k.ID, Created: time.Now().UTC().Format(time.RFC3339), Wrapped: []Stanza{st},
	}}}
	return kr, newBox(map[string]*Key{k.ID: k}, k), nil
}

// LoadKeyring lit kb.keys ; os.ErrNotExist signale une base en clair.
func LoadKeyring(path string) (*Keyring, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var kr Keyring
	if err := json.Unmarshal(data, &kr); err != nil {
		return nil, fmt.Errorf("%s : %w", path, err)
	}
	if kr.Version != 1 || kr.Suite != suiteName || len(kr.Keys) == 0 {
		return nil, fmt.Errorf("%s : trousseau d'un format inconnu", path)
	}
	return &kr, nil
}

// Save écrit le trousseau de façon atomique, lisible par le seul propriétaire.
func (kr *Keyring) Save(path string) error {
	data, err := json.MarshalIndent(kr, "", "  ")
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, append(data, '\n'), 0o600)
}

// Current est la clé de données courante.
func (kr *Keyring) Current() *KeyEntry { return &kr.Keys[len(kr.Keys)-1] }

// Recipients liste les destinataires de la clé courante.
func (kr *Keyring) Recipients() []Stanza { return kr.Current().Wrapped }

// Unlock ouvre toutes les clés de données que les identités permettent
// d'ouvrir. La clé courante et celle de l'index doivent en faire partie.
func (kr *Keyring) Unlock(ids []*Identity) (*Box, error) {
	byFpr := map[string]*Identity{}
	for _, id := range ids {
		byFpr[id.Recipient().Fingerprint()] = id
	}
	keys := map[string]*Key{}
	for _, e := range kr.Keys {
		for _, st := range e.Wrapped {
			id := byFpr[st.Fingerprint]
			if id == nil {
				continue
			}
			sealed, err := base64.StdEncoding.DecodeString(st.Sealed)
			if err != nil {
				return nil, fmt.Errorf("trousseau endommagé : %w", err)
			}
			secret, err := hpke.Open(id.priv, kdf, aead, info(e.ID), sealed)
			if err != nil {
				return nil, fmt.Errorf("trousseau endommagé ou falsifié (clé %s) : %w", e.ID, err)
			}
			if len(secret) != 32 {
				return nil, fmt.Errorf("trousseau endommagé (clé %s)", e.ID)
			}
			keys[e.ID] = &Key{ID: e.ID, secret: secret}
			break
		}
	}
	cur := keys[kr.Current().ID]
	if cur == nil || keys[kr.DBKey] == nil {
		return nil, ErrLocked
	}
	return newBox(keys, cur), nil
}

// AddRecipient enveloppe chaque clé connue de box pour un nouveau destinataire.
func (kr *Keyring) AddRecipient(box *Box, r Recipient, label string) error {
	fpr := r.Fingerprint()
	for i := range kr.Keys {
		e := &kr.Keys[i]
		if slices.ContainsFunc(e.Wrapped, func(s Stanza) bool { return s.Fingerprint == fpr }) {
			continue
		}
		k := box.keys[e.ID]
		if k == nil {
			return fmt.Errorf("la clé %s n'est pas déverrouillée", e.ID)
		}
		st, err := wrap(k, r, label)
		if err != nil {
			return err
		}
		e.Wrapped = append(e.Wrapped, st)
	}
	return nil
}

// RemoveRecipient retire un destinataire. Il garde peut-être une copie de la
// clé : pour lui couper vraiment l'accès, il faut aussi une rotation.
func (kr *Keyring) RemoveRecipient(fingerprint string) error {
	match := func(s Stanza) bool { return s.Fingerprint == fingerprint }
	found := false
	for _, e := range kr.Keys { // vérifier tout avant de toucher à quoi que ce soit
		n := 0
		for _, s := range e.Wrapped {
			if match(s) {
				n++
			}
		}
		if n > 0 {
			found = true
		}
		if n == len(e.Wrapped) {
			return errors.New("c'est le dernier destinataire : la base deviendrait illisible")
		}
	}
	if !found {
		return fmt.Errorf("aucun destinataire d'empreinte %s", fingerprint)
	}
	for i := range kr.Keys {
		kr.Keys[i].Wrapped = slices.DeleteFunc(kr.Keys[i].Wrapped, match)
	}
	return nil
}

// BeginRotation ajoute une nouvelle clé courante, enveloppée pour les mêmes
// destinataires. L'ancienne reste dans le trousseau, et box sait lire les
// deux, jusqu'à FinishRotation.
func (kr *Keyring) BeginRotation(box *Box) error {
	k, err := newKey()
	if err != nil {
		return err
	}
	e := KeyEntry{ID: k.ID, Created: time.Now().UTC().Format(time.RFC3339)}
	for _, old := range kr.Recipients() {
		r, err := ParseRecipient(old.Recipient)
		if err != nil {
			return err
		}
		st, err := wrap(k, r, old.Label)
		if err != nil {
			return err
		}
		e.Wrapped = append(e.Wrapped, st)
	}
	kr.Keys = append(kr.Keys, e)
	box.keys[k.ID] = k
	box.cur = k
	return nil
}

// FinishRotation oublie toutes les clés sauf la courante.
func (kr *Keyring) FinishRotation(box *Box) {
	cur := kr.Current()
	kr.Keys = []KeyEntry{*cur}
	kr.DBKey = cur.ID
	for id := range box.keys {
		if id != cur.ID {
			delete(box.keys, id)
		}
	}
}

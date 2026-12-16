package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIdentityRoundTrip(t *testing.T) {
	id, err := GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseIdentity(id.String())
	if err != nil || back.Recipient().String() != id.Recipient().String() {
		t.Fatalf("identité : %v", err)
	}
	r, err := ParseRecipient(id.Recipient().String())
	if err != nil || r.Fingerprint() != id.Recipient().Fingerprint() || len(r.Fingerprint()) != 16 {
		t.Fatalf("clé publique : %v", err)
	}
	ids, err := ParseIdentities(string(id.IdentityFile("test")))
	if err != nil || len(ids) != 1 || ids[0].String() != id.String() {
		t.Fatalf("fichier d'identité : %v", err)
	}
	for _, bad := range []string{"", "kbsec1", "kbsec1!!!", "kbpub1abc", id.Recipient().String()} {
		if _, err := ParseIdentity(bad); err == nil {
			t.Fatalf("identité invalide acceptée : %.20q", bad)
		}
	}
	if _, err := ParseRecipient(id.String()); err == nil {
		t.Fatal("une clé secrète acceptée comme clé publique")
	}
}

func TestSealOpen(t *testing.T) {
	id, _ := GenerateIdentity()
	_, box, err := NewKeyring(id.Recipient(), "test")
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("---\ntitle: Résilier mon abonnement\n---\nPréavis d'un mois.\n")
	a, _ := box.Seal(plain)
	b, _ := box.Seal(plain)
	if !IsSealed(a) || bytes.Contains(a, []byte("Résilier")) || bytes.Equal(a, b) {
		t.Fatal("chiffré : texte visible ou chiffrement déterministe")
	}
	if got, err := box.Open(a); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("ouverture : %v", err)
	}
	// Plaintext passes through untouched.
	if got, err := box.Open(plain); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("texte clair : %v", err)
	}
	// Any modified byte — header or body — is detected.
	for _, i := range []int{6, 20, headerLen + 3, len(a) - 1} {
		bad := bytes.Clone(a)
		bad[i] ^= 1
		if _, err := box.Open(bad); err == nil {
			t.Fatalf("falsification à l'octet %d non détectée", i)
		}
	}
	if _, err := box.Open(a[:headerLen-1]); !errors.Is(err, ErrTampered) {
		t.Fatalf("fichier tronqué : %v", err)
	}
	// Another base's key cannot read it, nor can a plain box.
	_, other, _ := NewKeyring(id.Recipient(), "autre")
	if _, err := other.Open(a); err == nil {
		t.Fatal("ouvert avec la clé d'une autre base")
	}
	if _, err := Plain().Open(a); !errors.Is(err, ErrLocked) {
		t.Fatalf("boîte en clair : %v", err)
	}
	if out, _ := Plain().Seal(plain); !bytes.Equal(out, plain) {
		t.Fatal("une boîte en clair ne doit pas chiffrer")
	}
}

func TestKeyring(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, KeyringFile)
	alice, _ := GenerateIdentity()
	bob, _ := GenerateIdentity()
	eve, _ := GenerateIdentity()

	kr, box, err := NewKeyring(alice.Recipient(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := box.Seal([]byte("secret"))
	if err := kr.Save(path); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); !windows && info.Mode().Perm() != 0o600 {
		t.Fatalf("droits du trousseau : %v", info.Mode())
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte(alice.String())) {
		t.Fatal("la clé secrète ne doit jamais être dans le trousseau")
	}

	kr, err = LoadKeyring(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Unlock([]*Identity{eve}); !errors.Is(err, ErrLocked) {
		t.Fatalf("ouvert par une identité étrangère : %v", err)
	}
	box, err = kr.Unlock([]*Identity{eve, alice})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := box.Open(sealed); err != nil || string(got) != "secret" {
		t.Fatalf("relecture : %v", err)
	}

	// Add bob, who can then open the same data.
	if err := kr.AddRecipient(box, bob.Recipient(), "bob"); err != nil {
		t.Fatal(err)
	}
	bobBox, err := kr.Unlock([]*Identity{bob})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := bobBox.Open(sealed); string(got) != "secret" {
		t.Fatal("bob ne lit pas")
	}

	// Rotation: both keys readable during, only the new one after.
	oldID := box.CurrentKeyID()
	if err := kr.BeginRotation(box); err != nil {
		t.Fatal(err)
	}
	if box.CurrentKeyID() == oldID || len(kr.Keys) != 2 || len(kr.Current().Wrapped) != 2 {
		t.Fatalf("rotation : %+v", kr.Keys)
	}
	resealed, _ := box.Seal([]byte("secret"))
	if SealedKeyID(resealed) != box.CurrentKeyID() {
		t.Fatal("le rechiffrement doit utiliser la nouvelle clé")
	}
	if got, _ := box.Open(sealed); string(got) != "secret" {
		t.Fatal("l'ancienne clé doit rester lisible pendant la rotation")
	}
	if b, err := kr.Unlock([]*Identity{bob}); err != nil || b.CurrentKeyID() != box.CurrentKeyID() {
		t.Fatalf("bob après rotation : %v", err)
	}
	kr.FinishRotation(box)
	if len(kr.Keys) != 1 || kr.DBKey != box.CurrentKeyID() {
		t.Fatalf("fin de rotation : %+v", kr)
	}
	if _, err := box.Open(sealed); err == nil {
		t.Fatal("l'ancienne clé doit être oubliée après la rotation")
	}

	// Removal.
	if err := kr.RemoveRecipient(bob.Recipient().Fingerprint()); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Unlock([]*Identity{bob}); !errors.Is(err, ErrLocked) {
		t.Fatal("bob retiré peut encore ouvrir")
	}
	if err := kr.RemoveRecipient(alice.Recipient().Fingerprint()); err == nil {
		t.Fatal("le dernier destinataire ne doit pas pouvoir être retiré")
	}

	// A tampered stanza is reported, not silently skipped.
	kr.Current().Wrapped[0].Sealed = strings.Replace(kr.Current().Wrapped[0].Sealed, "A", "B", 1)
	if _, err := kr.Unlock([]*Identity{alice}); err == nil || errors.Is(err, ErrLocked) {
		t.Fatalf("enveloppe falsifiée : %v", err)
	}
}

func TestIdentitiesFromEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a, _ := GenerateIdentity()
	b, _ := GenerateIdentity()
	f := filepath.Join(t.TempDir(), "b.key")
	if err := WriteIdentityFile(f, b, "b"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KB_IDENTITY_KEY", a.String())
	t.Setenv("KB_IDENTITY", f)
	ids, err := Identities()
	if err != nil || len(ids) != 2 {
		t.Fatalf("identités : %d %v", len(ids), err)
	}
	if err := WriteIdentityFile(f, b, "b"); err == nil {
		t.Fatal("un fichier d'identité existant ne doit jamais être écrasé")
	}
	if !windows {
		os.Chmod(f, 0o644)
		if _, err := Identities(); err == nil {
			t.Fatal("un fichier d'identité lisible par tous doit être refusé")
		}
	}

	t.Setenv("KB_IDENTITY_KEY", "")
	t.Setenv("KB_IDENTITY", "")
	id1, path, created, err := EnsureDefaultIdentity()
	if err != nil || !created {
		t.Fatalf("identité par défaut : %v", err)
	}
	id2, _, created, _ := EnsureDefaultIdentity()
	if created || id2.String() != id1.String() {
		t.Fatal("l'identité par défaut doit être réutilisée")
	}
	cfgDir, _ := os.UserConfigDir() // ~/.config sous Linux, ~/Library/Application Support sous macOS
	if ids, _ := Identities(); len(ids) != 1 || !strings.HasPrefix(path, cfgDir) {
		t.Fatalf("identité par défaut non trouvée : %v %s", ids, path)
	}
}

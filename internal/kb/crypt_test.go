package kb

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rateau/kblite/internal/agent"
	"github.com/rateau/kblite/internal/vault"
)

// isolateKeys empêche les tests de lire ou d'écrire la vraie identité de
// l'utilisateur, et renvoie une identité de test active.
func isolateKeys(t *testing.T) *vault.Identity {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KB_IDENTITY", "")
	t.Setenv("KB_LLM_MODEL", "")
	t.Setenv("KB_EMBED_MODEL", "")
	id, err := vault.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KB_IDENTITY_KEY", id.String())
	return id
}

// secretsOnDisk cherche des mots en clair dans tous les fichiers de la base,
// sauf la configuration et le trousseau.
func secretsOnDisk(t *testing.T, root string, words ...string) []string {
	t.Helper()
	var found []string
	filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		switch e.Name() {
		case "kb.json", vault.KeyringFile, ".gitignore":
			return nil
		}
		data, _ := os.ReadFile(p)
		for _, w := range words {
			if bytes.Contains(data, []byte(w)) || strings.Contains(p, strings.ToLower(w)) {
				found = append(found, filepath.Base(p)+" : "+w)
			}
		}
		return nil
	})
	return found
}

func TestEncryptedBase(t *testing.T) {
	id := isolateKeys(t)
	root := t.TempDir()
	if err := InitEncrypted(root, id.Recipient(), "test"); err != nil {
		t.Fatal(err)
	}
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if !k.Box.Encrypted() || k.Keyring == nil {
		t.Fatal("la base devrait être chiffrée")
	}
	ctx := context.Background()

	docID, err := k.CreateDoc(Doc{Title: "Horaires du support", Body: "Joignable de 9 h à 19 h, sauf le dimanche.", Tags: []string{"support"}})
	if err != nil {
		t.Fatal(err)
	}
	memRes, err := k.Remember(context.Background(), Memory{Text: "Le client Acme préfère être rappelé le matin.", Source: "test"})
	memID := memRes.ID
	if err != nil {
		t.Fatal(err)
	}
	it, _, err := k.Propose(ctx, agent.Entry{Title: "Exporter mes factures", Body: "Menu Facturation, bouton Exporter."}, "test")
	if err != nil {
		t.Fatal(err)
	}
	k.LogQuery("procédure de portabilité", SourceAPI, nil)

	// Les noms de fichiers ne disent rien du contenu.
	if strings.Contains(docID, "horaires") || strings.Contains(memID, "acme") || strings.Contains(it.ID, "exporter") {
		t.Fatalf("noms lisibles : %s %s %s", docID, memID, it.ID)
	}
	// Tout se lit et se cherche normalement.
	if hits, _ := k.Search(ctx, "horaires support dimanche", Filter{}, 3); len(hits) == 0 || hits[0].ID != docID {
		t.Fatalf("recherche : %+v", hits)
	}
	if raw, err := k.ReadFile(memID); err != nil || !strings.Contains(raw, "Acme") {
		t.Fatalf("lecture d'une mémoire : %v", err)
	}
	if _, err := k.Approve(it.ID, Edits{}); err != nil {
		t.Fatal(err)
	}
	k.Close()

	// Rien en clair sur le disque, index et journal compris.
	if leaks := secretsOnDisk(t, root, "Horaires", "dimanche", "Acme", "Facturation", "portabilit", "SQLite format 3", "Comment ajouter"); len(leaks) > 0 {
		t.Fatalf("texte en clair sur le disque : %v", leaks)
	}

	// Sans la bonne identité, la base ne s'ouvre pas.
	t.Setenv("KB_IDENTITY_KEY", "")
	if _, err := Open(root); !errors.Is(err, vault.ErrLocked) {
		t.Fatalf("ouverte sans identité : %v", err)
	}
	other, _ := vault.GenerateIdentity()
	t.Setenv("KB_IDENTITY_KEY", other.String())
	if _, err := Open(root); !errors.Is(err, vault.ErrLocked) {
		t.Fatalf("ouverte avec une identité étrangère : %v", err)
	}

	// Avec la bonne, tout est là ; un fichier déposé en clair est chiffré au passage.
	t.Setenv("KB_IDENTITY_KEY", id.String())
	os.WriteFile(filepath.Join(root, "docs", "depose.md"), []byte("---\ntitle: Note déposée\n---\nTexte confidentiel déposé.\n"), 0o644)
	k, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if hits, _ := k.Store.Search("confidentiel", Filter{}, 3); len(hits) != 1 {
		t.Fatalf("fichier déposé non indexé : %+v", hits)
	}
	if n, _ := k.Store.recentQueries(timeZero, ""); len(n) != 1 {
		t.Fatalf("journal des recherches perdu : %d", len(n))
	}
	k.Close()
	if leaks := secretsOnDisk(t, root, "confidentiel"); len(leaks) > 0 {
		t.Fatalf("fichier déposé resté en clair : %v", leaks)
	}

	// Un fichier falsifié est refusé, pas lu de travers.
	p := filepath.Join(root, "docs", docID+".md")
	data, _ := os.ReadFile(p)
	data[len(data)-5] ^= 1
	os.WriteFile(p, data, 0o644)
	if _, err := Open(root); err == nil || !errors.Is(err, vault.ErrTampered) {
		t.Fatalf("fichier falsifié accepté : %v", err)
	}
}

func TestEncryptedIndexTampering(t *testing.T) {
	id := isolateKeys(t)
	root := t.TempDir()
	InitEncrypted(root, id.Recipient(), "test")
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ { // assez de données pour remplir plusieurs pages
		k.Remember(context.Background(), Memory{Text: strings.Repeat("note numéro ", 30) + string(rune('a'+i%26)) + strings.Repeat("x", i), Source: "test"})
	}
	k.Close()

	// Témoin : sans falsification, l'index se rouvre et se lit.
	k, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if hits, err := k.Store.List(Filter{}); err != nil || len(hits) != 41 {
		t.Fatalf("relecture : %d %v", len(hits), err)
	}
	k.Close()

	db := filepath.Join(root, "kb.db")
	data, _ := os.ReadFile(db)
	if len(data) < 5*4096 {
		t.Fatalf("index trop petit pour le test : %d octets", len(data))
	}
	data[3*4096+100] ^= 0x40 // un bit au milieu de la quatrième page
	os.WriteFile(db, data, 0o644)

	k, err = Open(root)
	if err == nil {
		_, err = k.Store.List(Filter{})
		if err == nil {
			_, err = k.Store.db.Exec(`PRAGMA integrity_check`)
		}
		k.Close()
	}
	if err == nil {
		t.Fatal("page falsifiée non détectée")
	}
	t.Log("erreur attendue :", err)
}

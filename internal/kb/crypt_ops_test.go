package kb

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rateau/kblite/internal/vault"
)

// plainBaseWithState crée une base en clair avec une fiche, une mémoire, une
// proposition de fusion, une recherche, un vecteur et deux trous écartés.
func plainBaseWithState(t *testing.T) (root, docID, inboxID string) {
	t.Helper()
	root = t.TempDir()
	if err := Init(root); err != nil {
		t.Fatal(err)
	}
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	if docID, err = k.CreateDoc(Doc{Title: "Horaires du support", Body: "Joignable de 9 h à 19 h, sauf le dimanche."}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Remember(context.Background(), Memory{Text: "Le client Acme préfère être rappelé le matin.", Source: "test"}); err != nil {
		t.Fatal(err)
	}
	it, err := k.writeItem(Item{Kind: KindMerge, Target: docID, Doc: Doc{Title: "Horaires du support", Body: "De 8 h à 19 h."}})
	if err != nil {
		t.Fatal(err)
	}
	k.LogQuery("horaires du support", SourceAPI, []Hit{{ID: docID}})
	var hash string
	k.Store.db.QueryRow(`SELECT hash FROM docs WHERE id = ?`, docID).Scan(&hash)
	k.Store.db.Exec(`INSERT INTO vectors (id, model, hash, vec, updated) VALUES (?, 'm', ?, ?, 1)`, docID, hash, encodeVec([]float32{1, 0}))
	k.DismissGap("search:portabilite")
	k.DismissGap("question:" + it.ID)
	return root, docID, it.ID
}

func TestEncryptMigration(t *testing.T) {
	id := isolateKeys(t)
	root, oldDoc, oldItem := plainBaseWithState(t)
	if plainDatabase(filepath.Join(root, "kb.db")) == false {
		t.Fatal("l'index de départ devrait être en clair")
	}

	st, err := Encrypt(root, id.Recipient(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != 4 || st.Renamed != 4 || st.State == 0 {
		t.Fatalf("migration : %+v", st)
	}
	if leaks := secretsOnDisk(t, root, "Horaires", "dimanche", "Acme", "SQLite format 3", "horaires-du-support", "le-client-acme"); len(leaks) > 0 {
		t.Fatalf("texte en clair après migration : %v", leaks)
	}

	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	hits, _ := k.Store.Search("horaires support", Filter{}, 3)
	if len(hits) == 0 || hits[0].ID == oldDoc {
		t.Fatalf("fiche introuvable ou pas renommée : %+v", hits)
	}
	newDoc := hits[0].ID

	// La proposition de fusion vise toujours la bonne fiche.
	items, _ := k.Inbox()
	if len(items) != 1 || items[0].ID == oldItem || items[0].Target != newDoc || items[0].Current == nil {
		t.Fatalf("proposition après migration : %+v", items)
	}
	// Le journal, le vecteur et les trous écartés ont suivi les renommages.
	qs, _ := k.Store.recentQueries(timeZero, "")
	if len(qs) != 1 || qs[0].TopID != newDoc {
		t.Fatalf("journal : %+v", qs)
	}
	var vecID string
	k.Store.db.QueryRow(`SELECT v.id FROM vectors v JOIN docs d ON d.id = v.id AND d.hash = v.hash`).Scan(&vecID)
	if vecID != newDoc {
		t.Fatalf("vecteur perdu ou invalidé : %q", vecID)
	}
	dis := k.Store.dismissedGaps()
	if !dis["search:portabilite"] || !dis["question:"+items[0].ID] {
		t.Fatalf("trous écartés : %v", dis)
	}

	// Relancer ne refait rien.
	k.Close()
	if st, err := Encrypt(root, id.Recipient(), "test"); err != nil || st.Files != 0 {
		t.Fatalf("seconde migration : %+v %v", st, err)
	}
}

func TestRotateAndRevoke(t *testing.T) {
	alice := isolateKeys(t)
	root, _, _ := plainBaseWithState(t)
	if _, err := Encrypt(root, alice.Recipient(), "alice"); err != nil {
		t.Fatal(err)
	}
	bob, _ := vault.GenerateIdentity()
	krPath := filepath.Join(root, vault.KeyringFile)

	// Ajouter bob, puis le retirer et faire tourner la clé.
	box, kr, _ := Unlock(root)
	kr.AddRecipient(box, bob.Recipient(), "bob")
	kr.Save(krPath)
	oldKey := box.CurrentKeyID()
	if err := kr.RemoveRecipient(bob.Recipient().Fingerprint()); err != nil {
		t.Fatal(err)
	}
	kr.Save(krPath)

	st, err := Rotate(root)
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != 4 || st.State == 0 {
		t.Fatalf("rotation : %+v", st)
	}
	kr, _ = vault.LoadKeyring(krPath)
	if len(kr.Keys) != 1 || kr.Current().ID == oldKey || kr.DBKey != kr.Current().ID {
		t.Fatalf("trousseau après rotation : %+v", kr)
	}
	// Tout est rechiffré avec la nouvelle clé.
	walkMarkdown(filepath.Join(root, "docs"), func(p, _ string) error {
		if raw, _ := os.ReadFile(p); vault.SealedKeyID(raw) != kr.Current().ID {
			t.Fatalf("%s pas rechiffré", p)
		}
		return nil
	})
	// L'ancienne clé, que bob aurait pu garder, n'ouvre plus rien.
	if _, err := kr.Unlock([]*vault.Identity{bob}); err == nil {
		t.Fatal("bob ouvre encore la base")
	}
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if qs, _ := k.Store.recentQueries(timeZero, ""); len(qs) != 1 {
		t.Fatalf("journal perdu à la rotation : %d", len(qs))
	}
	k.Close()
}

func TestInterruptedRotation(t *testing.T) {
	id := isolateKeys(t)
	root := t.TempDir()
	InitEncrypted(root, id.Recipient(), "test")
	k, _ := Open(root)
	docID, _ := k.CreateDoc(Doc{Title: "Fiche", Body: "Contenu de la fiche."})
	k.Close()

	// Simule un arrêt juste après le début de la rotation et un premier fichier rechiffré.
	box, kr, _ := Unlock(root)
	kr.BeginRotation(box)
	kr.Save(filepath.Join(root, vault.KeyringFile))
	p := filepath.Join(root, "docs", docID+".md")
	plain, _ := box.ReadFile(p)
	box.WriteFile(p, plain, 0o644)

	// La base reste utilisable, avec des fichiers sous les deux clés.
	k, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if hits, _ := k.Store.Search("contenu fiche", Filter{}, 1); len(hits) != 1 {
		t.Fatal("base illisible pendant la rotation")
	}
	k.Close()
	if _, err := Rotate(root); err != nil {
		t.Fatal(err)
	}
	if kr, _ := vault.LoadKeyring(filepath.Join(root, vault.KeyringFile)); len(kr.Keys) != 1 {
		t.Fatal("rotation non terminée")
	}
}

func TestExport(t *testing.T) {
	id := isolateKeys(t)
	root := t.TempDir()
	InitEncrypted(root, id.Recipient(), "test")
	k, _ := Open(root)
	defer k.Close()
	k.CreateDoc(Doc{Title: "Horaires du support", Body: "De 9 h à 19 h."})
	k.Remember(context.Background(), Memory{Text: "Le client Acme préfère le matin.", Source: "test"})

	out := filepath.Join(t.TempDir(), "export")
	n, err := k.Export(out)
	if err != nil || n != 3 {
		t.Fatalf("export : %d %v", n, err)
	}
	data, err := os.ReadFile(filepath.Join(out, "horaires-du-support.md"))
	if err != nil || !strings.Contains(string(data), "De 9 h à 19 h.") {
		t.Fatalf("fiche exportée : %v", err)
	}
	mem := filepath.Join(out, "memories", time.Now().UTC().Format("2006-01-02")+"-le-client-acme-prefere-le-matin.md")
	if _, err := os.Stat(mem); err != nil {
		entries, _ := os.ReadDir(filepath.Join(out, "memories"))
		t.Fatalf("mémoire exportée : %v %v", err, entries)
	}
	if _, err := k.Export(out); err == nil {
		t.Fatal("export dans un dossier non vide accepté")
	}
}

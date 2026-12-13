package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/rateau/kblite/internal/config"
	"github.com/rateau/kblite/internal/kb"
	"github.com/rateau/kblite/internal/vault"
)

// recipientFor choisit qui recevra la clé d'une base qu'on chiffre :
// -recipient s'il est donné, sinon l'identité disponible (KB_IDENTITY_KEY,
// KB_IDENTITY, fichier par défaut), sinon une identité neuve créée dans le
// fichier par défaut.
func recipientFor(pub string) (vault.Recipient, string, error) {
	if pub != "" {
		r, err := vault.ParseRecipient(pub)
		return r, "clé fournie", err
	}
	ids, err := vault.Identities()
	if err != nil {
		return vault.Recipient{}, "", err
	}
	if len(ids) > 0 {
		return ids[0].Recipient(), "identité existante", nil
	}
	id, path, _, err := vault.EnsureDefaultIdentity()
	if err != nil {
		return vault.Recipient{}, "", err
	}
	fmt.Printf("Identité créée : %s\n", path)
	fmt.Println("  Sans ce fichier, la base est illisible : sauvegardez-le ailleurs que la base (gestionnaire de mots de passe, coffre).")
	return id.Recipient(), "nouvelle identité", nil
}

func cmdInit(root string, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	encrypt := fs.Bool("encrypt", false, "chiffrer la base")
	pub := fs.String("recipient", "", "clé publique kbpub1… qui recevra la clé de la base")
	label := fs.String("label", hostname(), "nom du destinataire dans le trousseau")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *encrypt || *pub != "" {
		r, how, err := recipientFor(*pub)
		if err != nil {
			return err
		}
		if err := kb.InitEncrypted(root, r, *label); err != nil {
			return err
		}
		fmt.Printf("Base chiffrée, clé enveloppée pour %s (%s, empreinte %s).\n", *label, how, r.Fingerprint())
	} else if err := kb.Init(root); err != nil {
		return err
	}
	abs, _ := filepath.Abs(root)
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	fmt.Printf("Base %s créée dans %s\n", cfg.ID, abs)
	fmt.Println("Renseigne llm.model et llm.api_key dans kb.json pour activer l'agent, puis lance `kb serve`.")
	return nil
}

func cmdEncrypt(root string, args []string) error {
	fs := flag.NewFlagSet("encrypt", flag.ContinueOnError)
	pub := fs.String("recipient", "", "clé publique kbpub1… qui recevra la clé de la base")
	label := fs.String("label", hostname(), "nom du destinataire dans le trousseau")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var r vault.Recipient
	if _, err := os.Stat(filepath.Join(root, vault.KeyringFile)); errors.Is(err, os.ErrNotExist) {
		var err error
		if r, _, err = recipientFor(*pub); err != nil {
			return err
		}
		fmt.Println("Chiffrement de la base. Arrêtez kb serve et kb mcp s'ils tournent sur cette base.")
	} else {
		fmt.Println("La base a déjà un trousseau : reprise de la migration.")
	}
	st, err := kb.Encrypt(root, r, *label)
	if err != nil {
		return err
	}
	fmt.Printf("%d fichier(s) chiffré(s) et renommé(s), %d ligne(s) d'index conservée(s).\n", st.Files, st.State)
	fmt.Println("Les anciens fichiers en clair sont supprimés, mais un disque peut en garder la trace :")
	fmt.Println("  si la base est dans Git, l'historique les contient encore ; repartez d'un dépôt neuf.")
	return nil
}

func cmdKeys(root string, args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("keys", flag.ContinueOnError)
	label := fs.String("label", "", "nom du destinataire")
	out := fs.String("o", "", "fichier où écrire la nouvelle identité")
	if err := fs.Parse(reorder(args)); err != nil {
		return err
	}
	krPath := filepath.Join(root, vault.KeyringFile)

	switch sub {
	case "new":
		id, err := vault.GenerateIdentity()
		if err != nil {
			return err
		}
		path := *out
		if path == "" {
			if path, err = vault.DefaultIdentityPath(); err != nil {
				return err
			}
			os.MkdirAll(filepath.Dir(path), 0o700)
		}
		if err := vault.WriteIdentityFile(path, id, *label); err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("%s existe déjà : choisissez un autre fichier avec -o", path)
			}
			return err
		}
		fmt.Printf("Identité écrite dans %s (gardez-la secrète).\nClé publique, à donner pour recevoir l'accès à une base :\n%s\n", path, id.Recipient())
		return nil
	case "public":
		ids, err := vault.Identities()
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return errors.New("aucune identité : `kb keys new` en crée une")
		}
		for _, id := range ids {
			fmt.Println(id.Recipient())
		}
		return nil
	}

	kr, err := vault.LoadKeyring(krPath)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("cette base n'est pas chiffrée : `kb encrypt` la chiffre")
	} else if err != nil {
		return err
	}

	switch sub {
	case "list":
		mine := map[string]bool{}
		if ids, err := vault.Identities(); err == nil {
			for _, id := range ids {
				mine[id.Recipient().Fingerprint()] = true
			}
		}
		fmt.Printf("Clé de données %s, %s\n", kr.Current().ID, kr.Suite)
		if len(kr.Keys) > 1 {
			fmt.Println("Rotation inachevée : relancez `kb keys rotate`.")
		}
		for _, s := range kr.Recipients() {
			you := ""
			if mine[s.Fingerprint] {
				you = "  ← vous"
			}
			fmt.Printf("  %s  %-20s ajouté le %s%s\n", s.Fingerprint, s.Label, s.Added[:10], you)
		}
		return nil
	case "add":
		if fs.NArg() != 1 {
			return errors.New("usage : kb keys add <kbpub1…> [-label nom]")
		}
		r, err := vault.ParseRecipient(fs.Arg(0))
		if err != nil {
			return err
		}
		box, _, err := kb.Unlock(root)
		if err != nil {
			return err
		}
		if err := kr.AddRecipient(box, r, *label); err != nil {
			return err
		}
		if err := kr.Save(krPath); err != nil {
			return err
		}
		fmt.Printf("Accès donné à %s (empreinte %s).\n", orDefault(*label, "ce destinataire"), r.Fingerprint())
		return nil
	case "remove":
		if fs.NArg() != 1 {
			return errors.New("usage : kb keys remove <empreinte>")
		}
		if err := kr.RemoveRecipient(fs.Arg(0)); err != nil {
			return err
		}
		if err := kr.Save(krPath); err != nil {
			return err
		}
		fmt.Println("Destinataire retiré. S'il a pu copier la clé, lancez `kb keys rotate` pour lui couper vraiment l'accès.")
		return nil
	case "rotate":
		fmt.Println("Nouvelle clé de données : tous les fichiers et l'index sont rechiffrés. Arrêtez kb serve et kb mcp.")
		st, err := kb.Rotate(root)
		if err != nil {
			return err
		}
		fmt.Printf("%d fichier(s) rechiffré(s), %d ligne(s) d'index conservée(s). L'ancienne clé est oubliée.\n", st.Files, st.State)
		return nil
	}
	return fmt.Errorf("sous-commande inconnue : keys %s (list, new, public, add, remove, rotate)", sub)
}

func cmdExport(k *kb.KB, args []string) error {
	if len(args) != 1 {
		return errors.New("usage : kb export <dossier>")
	}
	n, err := k.Export(args[0])
	if err != nil {
		return err
	}
	fmt.Printf("%d fichier(s) exporté(s) en clair dans %s. Ils ne sont plus protégés : rangez-les en lieu sûr.\n", n, args[0])
	return nil
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

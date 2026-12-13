package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/rateau/kblite/internal/host"
	"github.com/rateau/kblite/internal/vault"
)

// cmdHost : plusieurs bases (une par client) servies par un seul processus.
func cmdHost(args []string) error {
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("host", flag.ContinueOnError)
	dir := fs.String("dir", envOr("KB_HOST_DIR", "."), "dossier des bases")
	domain := fs.String("domain", os.Getenv("KB_HOST_DOMAIN"), "domaine : les bases sont servies sur <id>.<domaine>")
	listen := fs.String("listen", envOr("KB_HOST_LISTEN", "127.0.0.1:8080"), "adresse d'écoute")
	pub := fs.String("recipient", "", "clé publique kbpub1… du client, pour qu'il puisse ouvrir sa base lui-même")
	label := fs.String("label", "client", "nom du client dans le trousseau")
	plain := fs.Bool("plain", false, "base non chiffrée")
	if err := fs.Parse(reorder(args)); err != nil {
		return err
	}

	switch sub {
	case "serve":
		h, err := host.New(*dir, *domain, version)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return h.Serve(ctx, *listen)

	case "create":
		if err := os.MkdirAll(*dir, 0o700); err != nil {
			return err
		}
		var rs []vault.Recipient
		var labels []string
		if !*plain {
			// La base est chiffrée pour l'identité du serveur, qui doit pouvoir
			// l'ouvrir, et pour le client s'il a donné sa clé publique.
			r, _, err := recipientFor("")
			if err != nil {
				return err
			}
			rs, labels = append(rs, r), append(labels, "serveur")
			if *pub != "" {
				c, err := vault.ParseRecipient(*pub)
				if err != nil {
					return err
				}
				rs, labels = append(rs, c), append(labels, *label)
			}
		} else if *pub != "" {
			return errors.New("-recipient n'a de sens que pour une base chiffrée")
		}
		c, err := host.Create(*dir, rs, labels)
		if err != nil {
			return err
		}
		fmt.Printf("Base %s créée dans %s\n", c.ID, c.Dir)
		if *domain != "" {
			fmt.Printf("Adresse : https://%s.%s\n", c.ID, strings.Trim(*domain, "."))
		}
		fmt.Printf("Token   : %s\n", c.Token)
		fmt.Println("Le token n'est affiché qu'ici : transmettez-le au client par un canal sûr.")
		return nil

	case "list":
		ids, err := host.List(*dir)
		if err != nil {
			return err
		}
		for _, id := range ids {
			fmt.Println(id)
		}
		fmt.Fprintf(os.Stderr, "%d base(s)\n", len(ids))
		return nil
	}
	return errors.New("usage : kb host serve|create|list [-dir dossier] [-domain kblite.ai] [-listen :8080] [-recipient kbpub1…] [-plain]")
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

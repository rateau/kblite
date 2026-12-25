// Package kblite est la porte d'entrée publique du moteur kblite, pour les
// programmes Go qui l'embarquent (comme le service hébergé memor.to). Il ne
// fait qu'exposer, sous des noms stables, ce que la commande kb utilise.
package kblite

import (
	"context"
	"net/http"

	"github.com/rateau/kblite/internal/host"
	"github.com/rateau/kblite/internal/kb"
	"github.com/rateau/kblite/internal/server"
	"github.com/rateau/kblite/internal/vault"
)

type (
	// KB est une base ouverte.
	KB = kb.KB
	// Host sert plusieurs bases, une par client, depuis un seul processus.
	Host = host.Host
	// Created décrit une base créée par CreateBase.
	Created = host.Created
	// Recipient est une clé publique qui reçoit la clé de données d'une base.
	Recipient = vault.Recipient
)

// Open ouvre la base du dossier dir.
func Open(dir string) (*KB, error) { return kb.Open(dir) }

// Init crée une base non chiffrée dans dir.
func Init(dir string) error { return kb.Init(dir) }

// Handler renvoie l'API REST et le serveur MCP d'une base.
func Handler(k *KB, version string) http.Handler { return server.Handler(k, version) }

// Background lance les tâches de fond d'une base jusqu'à l'annulation de ctx.
func Background(ctx context.Context, k *KB) { server.Background(ctx, k) }

// NewHost prépare un hôte pour les bases du dossier dir, servies sur
// <id>.<domain>.
func NewHost(dir, domain, version string) (*Host, error) { return host.New(dir, domain, version) }

// CreateBase crée la base d'un client dans dir, chiffrée pour les
// destinataires donnés (aucun : base en clair), avec un token tiré au hasard.
func CreateBase(dir string, recipients []Recipient, labels []string) (Created, error) {
	return host.Create(dir, recipients, labels)
}

// ListBases renvoie les identifiants des bases du dossier dir.
func ListBases(dir string) ([]string, error) { return host.List(dir) }

// ParseRecipient lit une clé publique kbpub1….
func ParseRecipient(s string) (Recipient, error) { return vault.ParseRecipient(s) }

// ServerRecipient renvoie la clé publique de l'identité du serveur
// (KB_IDENTITY_KEY, KB_IDENTITY ou le fichier par défaut), en créant le
// fichier par défaut s'il n'existe aucune identité.
func ServerRecipient() (Recipient, error) {
	ids, err := vault.Identities()
	if err != nil {
		return Recipient{}, err
	}
	if len(ids) > 0 {
		return ids[0].Recipient(), nil
	}
	id, _, _, err := vault.EnsureDefaultIdentity()
	if err != nil {
		return Recipient{}, err
	}
	return id.Recipient(), nil
}

// Export écrit le contenu de la base, déchiffré, dans le dossier out, et
// renvoie le nombre de fichiers écrits.
func Export(k *KB, out string) (int, error) { return k.Export(out) }

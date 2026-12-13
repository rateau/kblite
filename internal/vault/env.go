package vault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultIdentityPath est le fichier d'identité de l'utilisateur, partagé par
// toutes ses bases : ~/.config/kb/identity.key sous Linux, l'équivalent sous
// macOS et Windows. Il est volontairement hors de toute base, pour qu'une
// copie de la base (sauvegarde, dépôt Git) n'emporte jamais la clé.
func DefaultIdentityPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "kb", "identity.key"), nil
}

// Identities rassemble les identités disponibles, dans l'ordre :
//   - KB_IDENTITY_KEY : une ou plusieurs clés kbsec1…, séparées par des
//     espaces ou des retours à la ligne (conteneurs, gestionnaires de secrets) ;
//   - KB_IDENTITY : un ou plusieurs chemins de fichiers d'identité, séparés
//     comme dans PATH ;
//   - le fichier d'identité par défaut, s'il existe.
func Identities() ([]*Identity, error) {
	var ids []*Identity
	if v := os.Getenv("KB_IDENTITY_KEY"); strings.TrimSpace(v) != "" {
		parsed, err := ParseIdentities(strings.Join(strings.Fields(v), "\n"))
		if err != nil {
			return nil, fmt.Errorf("KB_IDENTITY_KEY : %w", err)
		}
		ids = append(ids, parsed...)
	}
	if v := os.Getenv("KB_IDENTITY"); v != "" {
		for _, p := range filepath.SplitList(v) {
			if p == "" {
				continue
			}
			parsed, err := ReadIdentityFile(p)
			if err != nil {
				return nil, fmt.Errorf("KB_IDENTITY : %w", err)
			}
			ids = append(ids, parsed...)
		}
	}
	if p, err := DefaultIdentityPath(); err == nil {
		parsed, err := ReadIdentityFile(p)
		switch {
		case err == nil:
			ids = append(ids, parsed...)
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}
	}
	return ids, nil
}

// EnsureDefaultIdentity renvoie l'identité par défaut, et la crée si elle
// n'existe pas encore. created dit si elle vient d'être créée.
func EnsureDefaultIdentity() (id *Identity, path string, created bool, err error) {
	path, err = DefaultIdentityPath()
	if err != nil {
		return nil, "", false, err
	}
	ids, err := ReadIdentityFile(path)
	if err == nil {
		return ids[0], path, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, "", false, err
	}
	id, err = GenerateIdentity()
	if err != nil {
		return nil, "", false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, "", false, err
	}
	if err := WriteIdentityFile(path, id, "cet utilisateur"); err != nil {
		return nil, "", false, err
	}
	return id, path, true, nil
}

// WriteIdentityFile écrit une identité, lisible par le seul propriétaire, sans
// jamais écraser un fichier existant.
func WriteIdentityFile(path string, id *Identity, comment string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(id.IdentityFile(comment)); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

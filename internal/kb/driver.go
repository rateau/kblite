package kb

// Driver SQLite en Go pur (sans cgo). FTS5 est une extension séparée depuis
// ncruces v0.38 : on l'active pour chaque connexion. Pour changer de driver,
// seul ce fichier bouge.
//
// Une base chiffrée passe par le VFS "adiantum" : chaque page de 4 Kio de
// l'index, du journal WAL et des fichiers temporaires est chiffrée avec
// Adiantum (XChaCha12, AES-256, NH, Poly1305), un chiffrement par bloc large.
// Chaque page porte en plus une somme de contrôle calculée sur le texte clair,
// avant chiffrement : comme le moindre bit modifié dans une page chiffrée
// brouille la page entière au déchiffrement, une page falsifiée ou endommagée
// est détectée et la lecture échoue au lieu de rendre des données fausses.
// Ce qui n'est pas détecté : le retour d'une page à une ancienne version
// d'elle-même (restauration partielle d'une sauvegarde).
import (
	"database/sql"
	"encoding/hex"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum"
)

func init() {
	sqlite3.AutoExtension(fts5.Register)
}

// openDB ouvre l'index ; key (32 octets) le chiffre, nil le laisse en clair.
func openDB(path string, key []byte) (*sql.DB, error) {
	if key == nil {
		return sql.Open("sqlite3", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	}
	// La clé passe dans l'URI : le VFS ne sait rouvrir une base existante
	// qu'ainsi. Elle reste dans la mémoire du processus, comme la clé de
	// données dont elle dérive, et n'est jamais journalisée.
	dsn := "file:" + path + "?vfs=adiantum&hexkey=" + hex.EncodeToString(key) +
		"&_pragma=busy_timeout(5000)&_pragma=temp_store(memory)"
	return driver.Open(dsn, func(c *sqlite3.Conn) error {
		// Une mauvaise clé donne des pages illisibles : on le vérifie avant
		// toute écriture plutôt que d'abîmer la base.
		if err := c.Exec(`SELECT count(*) FROM sqlite_schema`); err != nil {
			return err
		}
		if err := c.EnableChecksums("main"); err != nil {
			return err
		}
		return c.Exec(`PRAGMA journal_mode=WAL`)
	})
}

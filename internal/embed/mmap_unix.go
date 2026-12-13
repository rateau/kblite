//go:build unix

package embed

import (
	"os"
	"syscall"
)

// mapFile projette le fichier en mémoire : seules les pages lues (les lignes
// des tokens rencontrés) sont chargées, un modèle de 500 Mo n'en occupe donc
// qu'une petite partie.
func mapFile(path string) ([]byte, func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if st.Size() == 0 {
		return nil, func() error { return nil }, nil
	}
	b, err := syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		data, err := os.ReadFile(path)
		return data, func() error { return nil }, err
	}
	return b, func() error { return syscall.Munmap(b) }, nil
}

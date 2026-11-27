package guard

import (
	"os"
	"path/filepath"
)

func writeBad(g *Guard, agent string) error {
	return os.WriteFile(filepath.Join(g.Policies.Dir, agent+".yaml"), []byte("actions: [\n"), 0o600)
}

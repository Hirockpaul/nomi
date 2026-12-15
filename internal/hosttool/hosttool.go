// Package hosttool finds helper programs on the host.
//
// Some tools Nomi needs (mke2fs from e2fsprogs) live in /usr/sbin or /sbin,
// which Debian and Ubuntu leave off a normal user's PATH. Looking only at PATH
// made the daemon refuse to start for a normal user on a machine where the
// tool was installed.
package hosttool

import (
	"os"
	"os/exec"
	"path/filepath"
)

// sbinDirs are searched after PATH.
var sbinDirs = []string{"/usr/local/sbin", "/usr/sbin", "/sbin"}

// Find returns the path of name: the first match on PATH, else in the system
// administration directories. It returns an error satisfying
// errors.Is(err, exec.ErrNotFound) when there is none.
func Find(name string) (string, error) {
	return find(name, sbinDirs)
}

func find(name string, extra []string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, d := range extra {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

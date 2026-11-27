package guest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// resolve maps a user path to an absolute path inside the workspace.
// Relative paths are relative to the workspace. Escapes are rejected, both
// lexically and through symlinks. (The guest is the real boundary; this stops
// accidents and makes tool behaviour predictable.)
func (s *Server) resolve(p string) (string, error) {
	if p == "" {
		return "", errors.New("path is required")
	}
	if strings.ContainsRune(p, 0) {
		return "", errors.New("invalid path")
	}
	root, err := filepath.EvalSymlinks(s.Workdir)
	if err != nil {
		return "", err
	}
	full := p
	if !filepath.IsAbs(full) {
		full = filepath.Join(s.Workdir, p)
	}
	full = filepath.Clean(full)
	if !within(s.Workdir, full) && !within(root, full) {
		return "", fmt.Errorf("path %q is outside the workspace", p)
	}
	// Resolve symlinks on the deepest existing ancestor and re-check.
	check := full
	for {
		if real, err := filepath.EvalSymlinks(check); err == nil {
			if !within(root, real) {
				return "", fmt.Errorf("path %q resolves outside the workspace", p)
			}
			break
		}
		parent := filepath.Dir(check)
		if parent == check {
			break
		}
		check = parent
	}
	return full, nil
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func decodeReq(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

func (s *Server) fileRead(w http.ResponseWriter, r *http.Request) {
	var req FileReadRequest
	if !decodeReq(w, r, &req) {
		return
	}
	p, err := s.resolve(req.Path)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeErr(w, 404, "cannot open file: "+errText(err))
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		writeErr(w, 400, "not a regular file")
		return
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxFileBytes))
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, FileReadResponse{Content: string(b), Size: fi.Size(), Truncated: fi.Size() > MaxFileBytes})
}

func (s *Server) fileWrite(w http.ResponseWriter, r *http.Request) {
	var req FileWriteRequest
	if !decodeReq(w, r, &req) {
		return
	}
	if len(req.Content) > MaxFileBytes {
		writeErr(w, 400, fmt.Sprintf("content exceeds %d bytes", MaxFileBytes))
		return
	}
	p, err := s.resolve(req.Path)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if p == filepath.Clean(s.Workdir) {
		writeErr(w, 400, "path is the workspace root")
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		writeErr(w, 500, errText(err))
		return
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if req.Append {
		flags = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	}
	f, err := os.OpenFile(p, flags, 0o644)
	if err != nil {
		writeErr(w, 500, errText(err))
		return
	}
	n, err := f.WriteString(req.Content)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		writeErr(w, 500, errText(err))
		return
	}
	writeJSON(w, 200, FileWriteResponse{Bytes: n})
}

func (s *Server) fileList(w http.ResponseWriter, r *http.Request) {
	var req FileListRequest
	if !decodeReq(w, r, &req) {
		return
	}
	if req.Path == "" {
		req.Path = "."
	}
	p, err := s.resolve(req.Path)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	des, err := os.ReadDir(p)
	if err != nil {
		writeErr(w, 404, "cannot list: "+errText(err))
		return
	}
	sort.Slice(des, func(i, j int) bool { return des[i].Name() < des[j].Name() })
	resp := FileListResponse{Entries: []FileEntry{}}
	for _, de := range des {
		if len(resp.Entries) >= MaxListEntries {
			resp.Truncated = true
			break
		}
		e := FileEntry{Name: de.Name(), IsDir: de.IsDir()}
		if fi, err := de.Info(); err == nil && !de.IsDir() {
			e.Size = fi.Size()
		}
		resp.Entries = append(resp.Entries, e)
	}
	writeJSON(w, 200, resp)
}

// errText strips the host-side path noise from os errors.
func errText(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

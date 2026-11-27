package guest

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileWriteReadListRoundTrip(t *testing.T) {
	s := newTestServer(t)
	if rec := post(t, s, "/v1/files/write", FileWriteRequest{Path: "a/b/note.txt", Content: "hello"}); rec.Code != 200 {
		t.Fatalf("write: %d %s", rec.Code, rec.Body)
	}
	post(t, s, "/v1/files/write", FileWriteRequest{Path: "a/b/note.txt", Content: " world", Append: true})
	rec := post(t, s, "/v1/files/read", FileReadRequest{Path: "a/b/note.txt"})
	var r FileReadResponse
	json.Unmarshal(rec.Body.Bytes(), &r)
	if r.Content != "hello world" || r.Size != 11 {
		t.Fatalf("read: %+v", r)
	}
	rec = post(t, s, "/v1/files/list", FileListRequest{Path: "a"})
	var l FileListResponse
	json.Unmarshal(rec.Body.Bytes(), &l)
	if len(l.Entries) != 1 || l.Entries[0].Name != "b" || !l.Entries[0].IsDir {
		t.Fatalf("list: %+v", l)
	}
}

func TestFilePathConfinement(t *testing.T) {
	s := newTestServer(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600)
	os.Symlink(outside, filepath.Join(s.Workdir, "link"))
	os.Symlink(filepath.Join(outside, "secret"), filepath.Join(s.Workdir, "filelink"))

	bad := []string{"../x", "a/../../x", "/etc/passwd", outside + "/secret", "link/secret", "filelink", "link/new.txt", "", "a\x00b"}
	for _, p := range bad {
		for _, ep := range []string{"/v1/files/read", "/v1/files/write", "/v1/files/list"} {
			if p == "" && ep == "/v1/files/list" {
				continue // empty list path means the workspace root
			}
			var body any = FileReadRequest{Path: p}
			if ep == "/v1/files/write" {
				body = FileWriteRequest{Path: p, Content: "pwned"}
			}
			if rec := post(t, s, ep, body); rec.Code == 200 {
				t.Errorf("%s %q should be rejected", ep, p)
			}
		}
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "secret")); string(b) != "x" {
		t.Fatal("file outside the workspace was modified")
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Fatal("file created outside the workspace")
	}
	// absolute path inside the workspace is fine
	if rec := post(t, s, "/v1/files/write", FileWriteRequest{Path: filepath.Join(s.Workdir, "ok.txt"), Content: "y"}); rec.Code != 200 {
		t.Fatalf("absolute in-workspace path rejected: %s", rec.Body)
	}
}

func TestFileLimits(t *testing.T) {
	s := newTestServer(t)
	big := strings.Repeat("a", MaxFileBytes+1)
	if rec := post(t, s, "/v1/files/write", FileWriteRequest{Path: "big", Content: big}); rec.Code == 200 {
		t.Fatal("oversize write accepted")
	}
	os.WriteFile(filepath.Join(s.Workdir, "huge"), []byte(strings.Repeat("b", MaxFileBytes+10)), 0o644)
	rec := post(t, s, "/v1/files/read", FileReadRequest{Path: "huge"})
	var r FileReadResponse
	json.Unmarshal(rec.Body.Bytes(), &r)
	if !r.Truncated || len(r.Content) != MaxFileBytes {
		t.Fatalf("truncated=%v len=%d", r.Truncated, len(r.Content))
	}
	if rec := post(t, s, "/v1/files/read", FileReadRequest{Path: "."}); rec.Code != http.StatusBadRequest {
		t.Fatalf("directory read: %d", rec.Code)
	}
}

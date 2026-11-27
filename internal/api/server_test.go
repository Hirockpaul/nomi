package api_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hirockpaul/nomi/internal/api"
	"github.com/Hirockpaul/nomi/internal/client"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestHealthAndOriginRejection(t *testing.T) {
	h := api.New("unused", quiet(), nil, api.Deps{}).Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/health", nil))
	if rec.Code != 200 {
		t.Fatalf("health: %d", rec.Code)
	}

	req := httptest.NewRequest("GET", "/api/v1/health", nil)
	req.Header.Set("Origin", "http://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("origin request should be forbidden, got %d", rec.Code)
	}
}

func TestDaemonLifecycleOverSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- api.New(sock, quiet(), nil, api.Deps{}).Run(ctx) }()

	c := client.New(sock)
	var err error
	for i := 0; i < 50; i++ {
		var h api.Health
		if h, err = c.Health(ctx); err == nil && h.OK {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("health never succeeded: %v", err)
	}
	if fi, _ := os.Stat(sock); fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v", fi.Mode().Perm())
	}
	if _, err := c.Status(ctx); err != nil {
		t.Fatal(err)
	}

	// A second daemon on the same socket must refuse to start.
	if err := api.New(sock, quiet(), nil, api.Deps{}).Run(context.Background()); err == nil {
		t.Fatal("expected second daemon to fail")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("socket not cleaned up")
	}
	if _, err := client.New(sock).Health(context.Background()); err != client.ErrNotRunning {
		t.Fatalf("want ErrNotRunning, got %v", err)
	}
}

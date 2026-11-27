package client

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// serve starts an HTTP server on a unix socket and returns its path.
func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	sock := filepath.Join(os.TempDir(), "nomi-client-test-"+filepath.Base(t.TempDir())+".sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); os.Remove(sock) })
	return sock
}

func TestLoginIsRequestedOnceAndTheRequestRetriedWithTheNewSession(t *testing.T) {
	var hits int32
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Header.Get("Authorization") != "Bearer nmi_s_fresh" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"authentication required","login":true}`))
			return
		}
		w.Write([]byte(`[]`))
	}))
	c := New(sock)
	asked := 0
	c.Authenticator = func(context.Context) (string, error) { asked++; return "nmi_s_fresh", nil }
	if _, err := c.Secrets(context.Background()); err != nil {
		t.Fatal(err)
	}
	if asked != 1 || atomic.LoadInt32(&hits) != 2 {
		t.Fatalf("asked=%d hits=%d", asked, hits)
	}
	// the new session is remembered: the next call needs no login
	if _, err := c.Secrets(context.Background()); err != nil || asked != 1 {
		t.Fatalf("second call: err=%v asked=%d", err, asked)
	}
}

func TestNoLoginLoopWhenTheSessionIsStillRefused(t *testing.T) {
	var hits int32
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"authentication required","login":true}`))
	}))
	c := New(sock)
	asked := 0
	c.Authenticator = func(context.Context) (string, error) { asked++; return "nmi_s_bad", nil }
	if _, err := c.Secrets(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if asked != 1 || atomic.LoadInt32(&hits) != 2 {
		t.Fatalf("must try the login once, not loop: asked=%d hits=%d", asked, hits)
	}
}

func TestWithoutAnAuthenticatorALoginRequiredAnswerIsAClearError(t *testing.T) {
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"authentication required","login":true}`))
	}))
	if _, err := New(sock).Secrets(context.Background()); !errors.Is(err, ErrLoginRequired) {
		t.Fatalf("want ErrLoginRequired, got %v", err)
	}
}

func TestAgentTokenIsSentAsBearerAndNeverAsTheActorHeader(t *testing.T) {
	var gotAuth, gotActor string
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotActor = r.Header.Get("Authorization"), r.Header.Get("X-Nomi-Actor")
		w.Write([]byte(`{"auth":"required"}`))
	}))
	c := New(sock).WithBearer("nmi_a_token")
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer nmi_a_token" || gotActor != "" {
		t.Fatalf("auth=%q actor=%q", gotAuth, gotActor)
	}
}

func TestWithBearerDoesNotMutateTheOriginalClient(t *testing.T) {
	var got string
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		w.Write([]byte(`{}`))
	}))
	base := New(sock)
	_ = base.WithBearer("nmi_a_x")
	base.Status(context.Background())
	if got != "" {
		t.Fatalf("original client leaked a credential: %q", got)
	}
}

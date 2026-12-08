package riftclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeAuthServer rotates refresh tokens like Rift: each one works once.
type fakeAuthServer struct {
	mu            sync.Mutex
	access        string
	refresh       string
	refreshStatus int // if non-zero, /auth/refresh fails with this status
	refreshes     atomic.Int32
}

func (f *fakeAuthServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/auth/refresh":
		f.refreshes.Add(1)
		if f.refreshStatus != 0 {
			http.Error(w, `{"error":{"message":"Internal Server Error"}}`, f.refreshStatus)
			return
		}
		var body struct {
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.RefreshToken != f.refresh {
			http.Error(w, `{"error":{"message":"Invalid refresh token"}}`, http.StatusUnauthorized)
			return
		}
		n := f.refreshes.Load()
		f.access, f.refresh = "access"+string(rune('0'+n)), "refresh"+string(rune('0'+n))
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": f.access, "refresh_token": f.refresh})
	default:
		if r.Header.Get("Authorization") != "Bearer "+f.access {
			http.Error(w, `{"error":{"message":"Invalid or expired token"}}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("[]"))
	}
}

func newTestClient(t *testing.T, f *fakeAuthServer) *Client {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := NewClient("stale", "refresh0")
	c.APIBase = srv.URL
	return c
}

func TestRefreshServerErrorIsNotUnauthorized(t *testing.T) {
	f := &fakeAuthServer{access: "fresh", refresh: "refresh0", refreshStatus: http.StatusInternalServerError}
	c := newTestClient(t, f)
	_, err := c.ListShards(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	if errors.Is(err, ErrUnauthorized) {
		t.Errorf("a 500 from /auth/refresh must not count as bad credentials: %v", err)
	}
}

func TestRefreshRejectedIsUnauthorized(t *testing.T) {
	f := &fakeAuthServer{access: "fresh", refresh: "other"}
	c := newTestClient(t, f)
	if _, err := c.ListShards(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("a rejected refresh token should be ErrUnauthorized, got %v", err)
	}
}

func TestConcurrent401sRefreshOnce(t *testing.T) {
	f := &fakeAuthServer{access: "fresh", refresh: "refresh0"}
	c := newTestClient(t, f)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.ListShards(context.Background())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("request failed: %v", err)
		}
	}
	if n := f.refreshes.Load(); n != 1 {
		t.Errorf("refreshed %d times, want 1", n)
	}
}

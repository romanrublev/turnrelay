package httpturn_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/httpturn"
)

const (
	relay  = "turn.example:5349"
	fields = `"username":"temp","password":"private","relays":["turn.example:5349"]`
	good   = `{` + fields + `,"ttl":60}`
)

func issuer(t *testing.T, handler http.HandlerFunc) httpturn.Options {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	return httpturn.Options{Endpoint: server.URL + "/issue", AllowedRelays: []string{relay}, Client: server.Client()}
}

func mustFetch(t *testing.T, opts httpturn.Options) provider.Fetcher {
	t.Helper()
	fetch, err := httpturn.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return fetch
}

func TestIssuer(t *testing.T) {
	expiry := time.Now().Add(time.Hour).Truncate(time.Second)
	var calls atomic.Int32
	opts := issuer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/issue" || r.Header.Get("Authorization") != "Bearer test-token" ||
			r.Header.Get("Accept") != "application/json" || r.Header.Get("Cache-Control") != "no-store" ||
			strings.Contains(fmt.Sprint(r.Header), "private-id") || r.ContentLength != 0 {
			t.Error("unexpected request")
		}
		if calls.Add(1) == 1 {
			io.WriteString(w, good)
			return
		}
		fmt.Fprintf(w, `{"username":"fresh","password":"new","relays":["[::1]:5349"],"expires_at":%q}`, expiry.Format(time.RFC3339))
	})
	opts.BearerToken = "test-token"
	opts.AllowedRelays = append(opts.AllowedRelays, "[::1]:5349")
	fetch := mustFetch(t, opts)
	clear(opts.AllowedRelays)
	before := time.Now()
	c, err := fetch(t.Context(), "private-id")
	if err != nil || c.Link != "private-id" || c.Username != "temp" || c.Password != "private" ||
		c.FetchedAt.Before(before) || c.ExpiresAt.Sub(c.FetchedAt) != time.Minute || !slices.Equal(c.Relays, []string{relay}) {
		t.Fatalf("unexpected first credential or expiry, err=%v", err)
	}
	next, err := fetch(t.Context(), "private-id")
	if err != nil || next.Username != "fresh" || !expiry.Equal(next.ExpiresAt) || !slices.Equal(next.Relays, []string{"[::1]:5349"}) {
		t.Fatalf("unexpected second credential or expiry, err=%v", err)
	}
}

func TestConfiguration(t *testing.T) {
	for _, change := range []func(*httpturn.Options){
		func(o *httpturn.Options) { o.Endpoint = "http://issuer.example" },
		func(o *httpturn.Options) { o.Endpoint = "https://:443/" },
		func(o *httpturn.Options) { o.Endpoint = "https://issuer.example/%private" },
		func(o *httpturn.Options) { o.Endpoint = "https://u:private@issuer.example" },
		func(o *httpturn.Options) { o.Endpoint = "https://issuer.example/#private" },
		func(o *httpturn.Options) { o.BearerToken = "private\r\n" },
		func(o *httpturn.Options) { o.AllowedRelays = nil },
		func(o *httpturn.Options) { o.AllowedRelays = []string{relay, "private:0"} },
	} {
		opts := httpturn.Options{Endpoint: "https://issuer.example", AllowedRelays: []string{relay}}
		change(&opts)
		if f, err := httpturn.New(opts); f != nil || err == nil || strings.Contains(err.Error(), "private") {
			t.Error("invalid configuration accepted or disclosed")
		}
	}
}

func TestResponseErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"limited", 429, "private", provider.ErrRateLimited},
		{"forbidden", 403, "private", provider.ErrFetch},
		{"unavailable", 503, "private", provider.ErrFetch},
		{"invalid JSON", 200, "private", provider.ErrInvalidCredential},
		{"trailing data", 200, good + "{}", provider.ErrInvalidCredential},
		{"oversize", 200, good + strings.Repeat(" ", 65536), provider.ErrInvalidCredential},
		{"missing password", 200, strings.Replace(good, "private", "", 1), provider.ErrInvalidCredential},
		{"untrusted relay", 200, strings.Replace(good, relay, relay+`","evil.example:5349`, 1), provider.ErrInvalidCredential},
		{"no lifetime", 200, `{` + fields + `}`, provider.ErrInvalidCredential},
		{"conflicting lifetimes", 200, `{` + fields + `,"ttl":60,"expires_at":"2099-01-01T00:00:00Z"}`, provider.ErrInvalidCredential},
		{"null and ttl", 200, `{` + fields + `,"expires_at":null,"ttl":60}`, provider.ErrInvalidCredential},
		{"duplicate key", 200, `{` + fields + `,"ttl":60,"ttl":600}`, provider.ErrInvalidCredential},
		{"bad expiry", 200, `{` + fields + `,"expires_at":"private"}`, provider.ErrInvalidCredential},
		{"stale", 200, `{` + fields + `,"expires_at":"2020-01-01T00:00:00Z"}`, provider.ErrInvalidCredential},
		{"zero expiry", 200, `{` + fields + `,"expires_at":"0001-01-01T00:00:00Z"}`, provider.ErrInvalidCredential},
		{"zero ttl", 200, `{` + fields + `,"ttl":0}`, provider.ErrInvalidCredential},
		{"ttl overflow", 200, `{` + fields + `,"ttl":18446744073709551615}`, provider.ErrInvalidCredential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetch := mustFetch(t, issuer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("unexpected token")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			c, err := fetch(t.Context(), "private")
			if err != tc.want || c.Password != "" || c.Username != "" || len(c.Relays) != 0 {
				t.Fatal("wrong error or partial credential returned")
			}
		})
	}
}

func TestNoRedirect(t *testing.T) {
	var followed atomic.Bool
	opts := issuer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/issue" {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, "/redirected", http.StatusFound)
	})
	opts.BearerToken = "private"
	opts.Client.CheckRedirect = func(*http.Request, []*http.Request) error {
		followed.Store(true)
		return nil
	}
	fetch := mustFetch(t, opts)
	if _, err := fetch(t.Context(), "id"); err != provider.ErrFetch || followed.Load() {
		t.Fatal("redirect followed")
	}
	if opts.Client.CheckRedirect(nil, nil) != nil || !followed.Load() {
		t.Fatal("modified original client")
	}
}

func TestUntrustedCertificate(t *testing.T) {
	opts := issuer(t, func(w http.ResponseWriter, r *http.Request) { t.Error("untrusted request") })
	opts.Client = nil
	if _, err := mustFetch(t, opts)(t.Context(), "id"); err != provider.ErrFetch {
		t.Fatal("untrusted issuer accepted or network error exposed")
	}
}

func TestCancellation(t *testing.T) {
	started := make(chan struct{})
	opts := issuer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fetch := mustFetch(t, opts)
	done := make(chan error, 1)
	go func() {
		_, err := fetch(ctx, "id")
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no request")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("lost context cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("blocked on response body")
	}
}

func TestClientDeadline(t *testing.T) {
	opts := issuer(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	opts.Client.Timeout = 100 * time.Millisecond
	if _, err := mustFetch(t, opts)(t.Context(), "id"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("lost client timeout")
	}
}

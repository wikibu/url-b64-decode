package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestDecodeBase64UTF8(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{"standard base64", "aGVsbG8gd29ybGQ=", "hello world", false},
		{"url-safe base64", "PDw_Pz4-", "<<??>>", false},
		{"utf8 chinese", "5L2g5aW9", "你好", false},
		{"surrounding whitespace", "  aGVsbG8=\n", "hello", false},
		{"invalid base64", "!!!not base64!!!", "", true},
		{"decoded not utf8", "gIE=", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodeBase64UTF8(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr = %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFetch(t *testing.T) {
	t.Run("success returns body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "aGVsbG8=")
		}))
		defer srv.Close()
		got, err := fetch(srv.Client(), srv.URL, 3, 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "aGVsbG8=" {
			t.Fatalf("got %q, want %q", got, "aGVsbG8=")
		}
	})

	t.Run("retries on 5xx then succeeds", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(&calls, 1) <= 2 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, "b2s=")
		}))
		defer srv.Close()
		got, err := fetch(srv.Client(), srv.URL, 3, 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "b2s=" {
			t.Fatalf("got %q, want %q", got, "b2s=")
		}
		if n := atomic.LoadInt32(&calls); n != 3 {
			t.Fatalf("server called %d times, want 3", n)
		}
	})

	t.Run("4xx fails without retry", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		_, err := fetch(srv.Client(), srv.URL, 3, 0)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if n := atomic.LoadInt32(&calls); n != 1 {
			t.Fatalf("server called %d times, want 1", n)
		}
	})

	t.Run("exhausted retries returns error", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		_, err := fetch(srv.Client(), srv.URL, 2, 0)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if n := atomic.LoadInt32(&calls); n != 3 {
			t.Fatalf("server called %d times, want 3", n)
		}
	})

	t.Run("timeout is retried then fails", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			time.Sleep(200 * time.Millisecond)
		}))
		defer srv.Close()
		client := &http.Client{Timeout: 50 * time.Millisecond}
		_, err := fetch(client, srv.URL, 1, 0)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if n := atomic.LoadInt32(&calls); n != 2 {
			t.Fatalf("server called %d times, want 2", n)
		}
	})

	t.Run("negative retries behaves as zero", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			fmt.Fprint(w, "b2s=")
		}))
		defer srv.Close()
		got, err := fetch(srv.Client(), srv.URL, -1, 0)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "b2s=" {
			t.Fatalf("got %q, want %q", got, "b2s=")
		}
		if n := atomic.LoadInt32(&calls); n != 1 {
			t.Fatalf("server called %d times, want 1", n)
		}
	})
}

func TestParseFlags(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		o, err := parseFlags([]string{"http://example.com"}, io.Discard)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if o.timeout != 10*time.Second {
			t.Errorf("timeout = %v, want 10s", o.timeout)
		}
		if o.retries != 3 {
			t.Errorf("retries = %d, want 3", o.retries)
		}
		if o.retryWait != time.Second {
			t.Errorf("retryWait = %v, want 1s", o.retryWait)
		}
		if o.output != "" {
			t.Errorf("output = %q, want empty", o.output)
		}
		if o.showVersion {
			t.Error("showVersion = true, want false")
		}
		if o.url != "http://example.com" {
			t.Errorf("url = %q, want %q", o.url, "http://example.com")
		}
	})

	t.Run("long flags", func(t *testing.T) {
		o, err := parseFlags([]string{
			"--timeout", "5s", "--retries", "7", "--retry-wait", "100ms",
			"--output", "out.txt", "http://example.com",
		}, io.Discard)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if o.timeout != 5*time.Second {
			t.Errorf("timeout = %v, want 5s", o.timeout)
		}
		if o.retries != 7 {
			t.Errorf("retries = %d, want 7", o.retries)
		}
		if o.retryWait != 100*time.Millisecond {
			t.Errorf("retryWait = %v, want 100ms", o.retryWait)
		}
		if o.output != "out.txt" {
			t.Errorf("output = %q, want %q", o.output, "out.txt")
		}
	})

	t.Run("short flags", func(t *testing.T) {
		o, err := parseFlags([]string{
			"-t", "5s", "-r", "7", "-w", "100ms",
			"-o", "out.txt", "http://example.com",
		}, io.Discard)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if o.timeout != 5*time.Second {
			t.Errorf("timeout = %v, want 5s", o.timeout)
		}
		if o.retries != 7 {
			t.Errorf("retries = %d, want 7", o.retries)
		}
		if o.retryWait != 100*time.Millisecond {
			t.Errorf("retryWait = %v, want 100ms", o.retryWait)
		}
		if o.output != "out.txt" {
			t.Errorf("output = %q, want %q", o.output, "out.txt")
		}
	})

	t.Run("short and long together, last wins", func(t *testing.T) {
		o, err := parseFlags([]string{"-t", "1s", "--timeout", "5s", "http://example.com"}, io.Discard)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if o.timeout != 5*time.Second {
			t.Errorf("timeout = %v, want 5s", o.timeout)
		}
	})

	t.Run("version long flag", func(t *testing.T) {
		o, err := parseFlags([]string{"--version"}, io.Discard)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !o.showVersion {
			t.Error("showVersion = false, want true")
		}
	})

	t.Run("version short flag", func(t *testing.T) {
		o, err := parseFlags([]string{"-v"}, io.Discard)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !o.showVersion {
			t.Error("showVersion = false, want true")
		}
	})

	t.Run("missing url returns error", func(t *testing.T) {
		if _, err := parseFlags(nil, io.Discard); err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("too many args returns error", func(t *testing.T) {
		if _, err := parseFlags([]string{"http://a.com", "http://b.com"}, io.Discard); err == nil {
			t.Fatal("expected error, got nil")
		}
	})
}

func TestWriteToFile(t *testing.T) {
	t.Run("writes content to file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.txt")
		if err := writeToFile(path, "你好 world"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading back: %v", err)
		}
		if got := string(data); got != "你好 world" {
			t.Fatalf("file content = %q, want %q", got, "你好 world")
		}
	})

	t.Run("overwrites existing file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.txt")
		if err := os.WriteFile(path, []byte("old content"), 0o644); err != nil {
			t.Fatalf("setup: %v", err)
		}
		if err := writeToFile(path, "new"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading back: %v", err)
		}
		if got := string(data); got != "new" {
			t.Fatalf("file content = %q, want %q", got, "new")
		}
	})

	t.Run("missing directory returns error", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "no-such-dir", "out.txt")
		if err := writeToFile(path, "x"); err == nil {
			t.Fatal("expected error, got nil")
		}
	})
}

func TestVersionLine(t *testing.T) {
	tests := []struct {
		name    string
		version string
		commit  string
		date    string
		want    string
	}{
		{"release build", "v1.0.0", "6a07da1", "2026-08-25T10:00:00Z",
			"url-b64-decode v1.0.0 (commit 6a07da1, built 2026-08-25T10:00:00Z)"},
		{"dev build", "dev", "none", "unknown",
			"url-b64-decode dev (commit none, built unknown)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := versionLine(tt.version, tt.commit, tt.date); got != tt.want {
				t.Fatalf("versionLine() = %q, want %q", got, tt.want)
			}
		})
	}
}

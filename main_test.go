package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestInputModuleFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-i", "input.txt", "-m", "mapping.ini"},
		{"--input", "input.txt", "--module", "https://example.org/mapping.ini"},
		{"-m", "mapping.ini", "https://example.org/data.b64"},
	} {
		if _, err := parseFlags(args, io.Discard); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"-i", "nodes.txt", "https://example.org/sub"},
		{"-m", "mapping.ini"}, {"--input="}, {"-i", "", "https://example.org"},
		{"-m", " ", "https://example.org"}, {"-i", "nodes.txt", "--module="},
	} {
		if _, err := parseFlags(args, io.Discard); err == nil {
			t.Errorf("accepted invalid args %v", args)
		}
	}
	var help bytes.Buffer
	_, err := parseFlags([]string{"--help"}, &help)
	if !errors.Is(err, flag.ErrHelp) || !strings.Contains(help.String(), "--input") || !strings.Contains(help.String(), "--module") {
		t.Error("missing input/module help")
	}
	if !strings.Contains(help.String(), "映射模块") {
		t.Error("help should describe the optional mapping module")
	}
}

func fixture(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCLI(args ...string) (int, string, string) {
	var out, diag bytes.Buffer
	code := run(append([]string{"-w", "0"}, args...), &out, &diag)
	return code, out.String(), diag.String()
}

func TestLocalModule(t *testing.T) {
	module := fixture(t, "mapping.ini", "\ufeff#!name=Test\r\nignore.test=bad.test\r\n"+
		"[Host]\r\n ; comment\r\n # comment\r\n// comment\n\n"+
		" self.test = SELF.test \r\n OLD.test\t= new.test  # comment\r\n"+
		"new.test=next.test\n[Script]\nold.test=ignored.test\n")
	const prefix = "\ufeff  ss://BASE64_USERINFO@"
	const suffix = ":01234/?plugin=obfs-local%3bobfs%3Dhttp%3Bobfs-host%3Dold.test#旧 old.test@old.test:1234  \r\n"
	const other = "\nss://user@sub.old.test:1234\nss://user@old.test.other:1\r\n" +
		"ss://user@self.test:1234\nvmess://user@old.test:1234\n# comment\n"
	input := fixture(t, "in.txt", prefix+"old.test"+suffix+other+"ss://x@OLD.TEST:80")
	want := prefix + "new.test" + suffix + other + "ss://x@new.test:80"
	code, out, diag := runCLI("-i", input, "--module", module)
	if code != 0 || out != want {
		t.Fatalf("code %d, output %q, diagnostics %q", code, out, diag)
	}
	for _, msg := range []string{"模块有效映射规则：2", "节点总数：5", "成功替换：2", "未匹配：3"} {
		if !strings.Contains(diag, msg) {
			t.Errorf("missing %q in %q", msg, diag)
		}
	}
	if strings.Contains(diag, "USERINFO") {
		t.Error("leaked node details")
	}
	output := filepath.Join(t.TempDir(), "out.txt")
	code, out, diag = runCLI("--input", input, "-m", module, "-o", output)
	data, err := os.ReadFile(output)
	if code != 0 || out != "" || string(data) != want || err != nil {
		t.Fatalf("file output failed: code %d, %s, %v", code, diag, err)
	}
}

func TestLocalInput(t *testing.T) {
	const content = "你好\r\nss://x@a.test:1\n"
	path := fixture(t, "input.txt", content)
	if code, out, diag := runCLI("-i", path); code != 0 || out != content || diag != "" {
		t.Fatalf("local input: %d, %q, %q", code, out, diag)
	}
	if code, out, _ := runCLI("-i", path, "https://example.org"); code != 2 || out != "" {
		t.Error("conflicting sources must be a usage error")
	}
	for _, input := range []string{path + ".missing", fixture(t, "bad.txt", "\xff")} {
		if code, out, diag := runCLI("-i", input); code != 1 || out != "" || !strings.Contains(diag, "输入") {
			t.Errorf("bad input: %d, %q, %q", code, out, diag)
		}
	}
	if code, _, _ := runCLI("-i", path, "-o", path); code == 0 {
		t.Error("allowed overwriting the input")
	}
}

func TestModuleNoMatch(t *testing.T) {
	const nodes = "ss://x@other.test:443?next=@old.test:123#remark\n" +
		"ss://other.test:123/path@old.test:80\nss://text @old.test:80\n" +
		"ss://x@old.test:notaport\nss://x@old.test:65536\nss://x@old.test\n" +
		"ss://opaque#@old.test:80\nss://x@[::1]:8080\nss://@old.test:80\n"
	input := fixture(t, "in.txt", nodes)
	for _, rule := range []string{"old.test=new.test", "old.test=old.test"} {
		module := fixture(t, "mapping.ini", "\ufeff[Host]\n"+rule)
		code, out, diag := runCLI("-i", input, "-m", module)
		if code != 0 || out != nodes || !strings.Contains(diag, "警告") {
			t.Errorf("no match: %d, %q, %q", code, out, diag)
		}
	}
}

func TestModuleErrors(t *testing.T) {
	input := fixture(t, "in.txt", "ss://private@old.test:80")
	output := fixture(t, "out.txt", "untouched")
	for _, content := range []string{
		"", "[Other]\na.test=b.test", "[Host]\n", "[Host]\n\xff", "[Host]\nmalformed",
		"[Host]\nold.test=https://secret.test", "[Host]\nold.test=secret.test:80",
		"[Host]\nold.test=a..test", "[Host]\nold.test=-bad.test", "[Host]\nold.test=secret.test?x",
		"[Host]\nold.test=foo@secret.test", "[Host]\nold.test=*.test", "[Host]\nold.test=",
		"[Host]\nold.test=" + strings.Repeat("a", 64) + ".test",
	} {
		module := fixture(t, "bad.ini", content)
		code, out, diag := runCLI("-i", input, "-m", module, "-o", output)
		if code != 1 || out != "" || !strings.Contains(diag, "模块") || strings.Contains(diag, "secret") || strings.Contains(diag, "private") {
			t.Errorf("invalid module %q: %d, %q, %q", content, code, out, diag)
		}
	}
	if code, out, diag := runCLI("-i", input, "-m", input+".missing"); code != 1 || out != "" || !strings.Contains(diag, "模块") {
		t.Errorf("missing module: %d, %q, %q", code, out, diag)
	}
	if data, err := os.ReadFile(output); err != nil || string(data) != "untouched" {
		t.Error("module failure must leave existing output intact")
	}
}

func TestOnlineModule(t *testing.T) {
	const original = "ss://demo@old.test:1234?plugin=test#HK\n"
	for _, tc := range []struct {
		name                string
		status, calls, code int
	}{
		{"success", 200, 1, 0},
		{"retry 5xx", 503, 3, 0},
		{"stop on 4xx", 403, 1, 1},
		{"timeout", 0, 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var subs, modules atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/sub":
					subs.Add(1)
					fmt.Fprint(w, base64.StdEncoding.EncodeToString([]byte(original)))
				case "/module":
					n := modules.Add(1)
					if tc.status == 0 {
						<-r.Context().Done()
						return
					}
					if n < 3 && tc.status != 200 {
						http.Error(w, "private", tc.status)
						return
					}
					fmt.Fprint(w, "[Host]\nold.test=new.test\n")
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			code, out, diag := runCLI("-t", "150ms", "-r", "2", "-m", srv.URL+"/module?token=private", srv.URL+"/sub?token=private")
			if code != tc.code || subs.Load() != 1 || int(modules.Load()) != tc.calls || strings.Contains(diag, "private") {
				t.Fatalf("code %d, subscription requests %d, module requests %d, diagnostics %q", code, subs.Load(), modules.Load(), diag)
			}
			if code == 0 {
				if out != "ss://demo@new.test:1234?plugin=test#HK\n" || !strings.Contains(diag, "成功替换：1") {
					t.Fatalf("unexpected result %q, %q", out, diag)
				}
			} else if out != "" || !strings.Contains(diag, "下载模块") {
				t.Fatalf("unexpected failure %q, %q", out, diag)
			}
		})
	}
}

func TestCLIDiagnostics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			fmt.Fprint(w, "aGVsbG8=")
			return
		}
		fmt.Fprint(w, "ss://private@secret.test:1234")
	}))
	defer srv.Close()
	if code, out, diag := runCLI(srv.URL + "/ok"); code != 0 || out != "hello\n" || diag != "" {
		t.Fatalf("legacy decode: %d, %q, %q", code, out, diag)
	}
	for _, args := range [][]string{
		{srv.URL + "/bad?token=private"}, {"-m", srv.URL + "/module", srv.URL + "/bad?token=private"},
		{"http://[invalid/?token=private"}, {"-m", "ftp://host/private", srv.URL + "/ok"},
		{"-m", "http://[invalid/?token=private", srv.URL + "/ok"},
	} {
		code, out, diag := runCLI(args...)
		if code != 1 || out != "" || diag == "" || strings.Contains(diag, "private") {
			t.Errorf("expected a runtime error without credentials, got %d, %q, %q", code, out, diag)
		}
	}
	for _, args := range [][]string{
		{"-i", srv.URL + "/sub?token=private"},
		{"-t", srv.URL + "/sub?token=private"},
		{"-o", srv.URL + "/sub?token=private", srv.URL + "/ok"},
	} {
		if code, out, diag := runCLI(args...); code == 0 || out != "" || strings.Contains(diag, "private") {
			t.Errorf("URL passed as an option value was not safely rejected: %d", code)
		}
	}
}

func TestModuleTruncated4xx(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "short")
	}))
	defer srv.Close()
	input := fixture(t, "in.txt", "ss://user@old.test:80")
	code, out, diag := runCLI("-i", input, "-m", srv.URL)
	if code != 1 || out != "" || calls.Load() != 1 || !strings.Contains(diag, "403") {
		t.Fatalf("truncated 403: code %d, calls %d, diag %q", code, calls.Load(), diag)
	}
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

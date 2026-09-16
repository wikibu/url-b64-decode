package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

// decodeBase64UTF8 trims surrounding whitespace, decodes standard or
// URL-safe base64, and verifies the result is valid UTF-8.
func decodeBase64UTF8(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		var urlErr error
		data, urlErr = base64.URLEncoding.DecodeString(s)
		if urlErr != nil {
			return "", fmt.Errorf("invalid base64 (input starts with %q): %v", head(s, 100), err)
		}
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("decoded content is not valid UTF-8 (input starts with %q)", head(s, 100))
	}
	return string(data), nil
}

// head returns at most the first n bytes of s, for error messages.
func head(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// fetch GETs url, returning the response body on any 2xx status.
// Network errors, timeouts, and 5xx responses are retried up to
// `retries` times with `retryWait` between attempts; 4xx fails immediately.
func fetch(client *http.Client, url string, retries int, retryWait time.Duration) (string, error) {
	if retries < 0 {
		retries = 0
	}
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			time.Sleep(retryWait)
		}
		body, retryable, err := doGet(client, url)
		if err == nil {
			return body, nil
		}
		if !retryable {
			return "", err
		}
		lastErr = err
	}
	return "", fmt.Errorf("all %d attempts failed, last error: %v", retries+1, lastErr)
}

func doGet(client *http.Client, url string) (body string, retryable bool, err error) {
	resp, err := client.Get(url)
	if err != nil {
		return "", true, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", true, err
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return string(data), false, nil
	case resp.StatusCode >= 500:
		return "", true, fmt.Errorf("server error: HTTP %d", resp.StatusCode)
	default:
		return "", false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
}

// version, commit, and date are set via -ldflags at release build time;
// the defaults identify a local development build.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// versionLine formats the -version output line.
func versionLine(version, commit, date string) string {
	return fmt.Sprintf("url-b64-decode %s (commit %s, built %s)", version, commit, date)
}

// errUsage reports a command-line usage error; parseFlags has already
// printed the usage text when it is returned.
var errUsage = errors.New("usage error")

// usageText is printed on -h and on argument errors.
const usageText = `用法: url-b64-decode [选项] <URL>

选项:
  -t, --timeout duration     单次请求超时（默认 10s）
  -r, --retries int          网络错误与 5xx 重试次数（默认 3）
  -w, --retry-wait duration  重试间隔（默认 1s）
  -o, --output file          将解码结果保存到文件，而非打印到 stdout
  -v, --version              显示版本信息并退出
`

// options holds the parsed command-line configuration.
type options struct {
	timeout     time.Duration
	retries     int
	retryWait   time.Duration
	output      string
	showVersion bool
	url         string
}

// parseFlags parses args into options. Each option has a short and a long
// name bound to the same variable; if both are given, the last one wins.
// Diagnostics and usage go to out.
func parseFlags(args []string, out io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("url-b64-decode", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.DurationVar(&o.timeout, "t", 10*time.Second, "")
	fs.DurationVar(&o.timeout, "timeout", 10*time.Second, "")
	fs.IntVar(&o.retries, "r", 3, "")
	fs.IntVar(&o.retries, "retries", 3, "")
	fs.DurationVar(&o.retryWait, "w", time.Second, "")
	fs.DurationVar(&o.retryWait, "retry-wait", time.Second, "")
	fs.StringVar(&o.output, "o", "", "")
	fs.StringVar(&o.output, "output", "", "")
	fs.BoolVar(&o.showVersion, "v", false, "")
	fs.BoolVar(&o.showVersion, "version", false, "")
	fs.Usage = func() { fmt.Fprint(out, usageText) }
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() != 1 && !o.showVersion {
		fs.Usage()
		return options{}, errUsage
	}
	if fs.NArg() > 0 {
		o.url = fs.Arg(0)
	}
	return o, nil
}

// writeToFile saves content to path, overwriting any existing file.
func writeToFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o644)
}

func main() {
	opts, err := parseFlags(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(2)
	}
	if opts.showVersion {
		fmt.Println(versionLine(version, commit, date))
		os.Exit(0)
	}

	client := &http.Client{Timeout: opts.timeout}
	body, err := fetch(client, opts.url, opts.retries, opts.retryWait)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	decoded, err := decodeBase64UTF8(body)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if opts.output != "" {
		if err := writeToFile(opts.output, decoded); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	fmt.Println(decoded)
}

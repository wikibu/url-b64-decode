package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	errBase64 = errors.New("invalid base64")
	errUTF8   = errors.New("decoded content is not valid UTF-8")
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
			return "", fmt.Errorf("%w (input starts with %q): %v", errBase64, head(s, 100), err)
		}
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("%w (input starts with %q)", errUTF8, head(s, 100))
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
		// net/http errors may contain the full subscription URL.
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return "", true, errors.New("请求超时")
		}
		return "", true, errors.New("请求失败，请检查 URL 或网络连接")
	}
	defer resp.Body.Close()
	// A truncated error body must not turn a 4xx into a retryable error.
	switch {
	case resp.StatusCode >= 500:
		return "", true, fmt.Errorf("server error: HTTP %d", resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return "", false, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", true, errors.New("读取 HTTP 响应失败")
	}
	return string(data), false, nil
}

// Only accept literal DNS names. A rule cannot inject a port, path or query.
var domainLabel = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")

func validDomain(name string) bool {
	if len(name) > 253 || !strings.Contains(name, ".") {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if !domainLabel.MatchString(label) {
			return false
		}
	}
	last := name[strings.LastIndexByte(name, '.')+1:]
	return strings.Trim(last, "0123456789") != ""
}

func parseHosts(module string) (map[string]string, error) {
	if !utf8.ValidString(module) {
		return nil, errors.New("模块不是有效的 UTF-8 文本")
	}
	hosts := make(map[string]string)
	var inHost, foundRule bool
	lineNo := 0
	for line := range strings.Lines(strings.TrimPrefix(module, "\ufeff")) {
		lineNo++
		line = strings.TrimSpace(line)
		for _, marker := range []string{"#", ";", "//"} {
			if i := strings.Index(line, marker); i == 0 || (i > 0 && (line[i-1] == ' ' || line[i-1] == '\t')) {
				line = strings.TrimSpace(line[:i])
			}
		}
		if strings.HasPrefix(line, "[") {
			inHost = strings.EqualFold(line, "[Host]")
			continue
		}
		if !inHost || line == "" {
			continue
		}
		src, dst, ok := strings.Cut(line, "=")
		src, dst = strings.TrimSpace(src), strings.TrimSpace(dst)
		if !ok || !validDomain(src) || !validDomain(dst) {
			return nil, fmt.Errorf("模块第 %d 行的 [Host] 域名映射无效", lineNo)
		}
		foundRule = true
		if !strings.EqualFold(src, dst) {
			hosts[strings.ToLower(src)] = dst
		}
	}
	if !foundRule {
		return nil, errors.New("模块中未找到 [Host] 域名规则")
	}
	return hosts, nil
}

// Match only the server in ss://userinfo@server:port, slicing the original
// bytes so the credentials, escaped plugin options and fragment stay intact.
func replaceServer(node string, hosts map[string]string) (string, bool) {
	authority := node[len("ss://"):]
	if i := strings.IndexAny(authority, "/?#"); i >= 0 {
		authority = authority[:i]
	}
	user, server, ok := strings.Cut(authority, "@")
	if !ok || user == "" || strings.ContainsAny(user, " \t\r\n") {
		return node, false
	}
	host, port, ok := strings.Cut(server, ":")
	if !ok || !validDomain(host) {
		return node, false
	}
	target, matched := hosts[strings.ToLower(host)]
	if !matched {
		return node, false
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return node, false
	}
	start := len("ss://") + len(user) + 1
	return node[:start] + target + node[start+len(host):], true
}

func mapNodes(text string, hosts map[string]string) (string, int, int) {
	var result strings.Builder
	total, replaced := 0, 0
	for line := range strings.Lines(text) {
		node := strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if len(node) >= len("ss://") && strings.EqualFold(node[:len("ss://")], "ss://") {
			total++
			if mapped, ok := replaceServer(node, hosts); ok {
				replaced++
				line = strings.Replace(line, node, mapped, 1)
			}
		}
		result.WriteString(line)
	}
	return result.String(), total, replaced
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
      url-b64-decode [选项] -i <文件>

选项:
  -i, --input file           读取已解码的 UTF-8 文本，与 URL 二选一
  -m, --module URL或文件     加载可选的域名映射模块，统计写入 stderr
  -t, --timeout duration     单次请求超时（默认 10s）
  -r, --retries int          网络错误与 5xx 重试次数（默认 3）
  -w, --retry-wait duration  重试间隔（默认 1s）
  -o, --output file          将结果保存到文件，stdout 保持为空
  -v, --version              显示版本信息并退出
`

// options holds the parsed command-line configuration.
type options struct {
	input       string
	module      string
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
	// flag's default diagnostics echo invalid values, which can be URLs.
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.input, "i", "", "")
	fs.StringVar(&o.input, "input", "", "")
	fs.StringVar(&o.module, "m", "", "")
	fs.StringVar(&o.module, "module", "", "")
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
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			if strings.Contains(err.Error(), "://") {
				fmt.Fprintln(out, "参数错误，请检查 URL 的位置")
			} else {
				fmt.Fprintln(out, err)
			}
		}
		fmt.Fprint(out, usageText)
		return options{}, err
	}
	empty := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "i", "input", "m", "module":
			if strings.TrimSpace(f.Value.String()) == "" {
				empty = true
			}
		}
	})
	validSource := (o.input == "" && fs.NArg() == 1) || (o.input != "" && fs.NArg() == 0)
	if !o.showVersion && (empty || !validSource || isURL(o.input) || isURL(o.output)) {
		fmt.Fprint(out, usageText)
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

func readInput(client *http.Client, opts options) (string, error) {
	if opts.input != "" {
		data, err := os.ReadFile(opts.input)
		if err != nil {
			return "", fmt.Errorf("读取输入文件失败: %w", err)
		}
		if !utf8.Valid(data) {
			return "", errors.New("输入文件不是有效的 UTF-8 文本")
		}
		return string(data), nil
	}
	body, err := fetch(client, opts.url, opts.retries, opts.retryWait)
	if err != nil {
		return "", fmt.Errorf("下载输入内容失败: %w", err)
	}
	// Keep the decoder's input preview out of CLI diagnostics.
	text, err := decodeBase64UTF8(body)
	if errors.Is(err, errBase64) {
		return "", errBase64
	}
	if errors.Is(err, errUTF8) {
		return "", errUTF8
	}
	return text, err
}

// A drive letter followed by forward slashes is still a Windows path.
func isURL(s string) bool {
	return strings.Index(s, "://") > 1
}

func readModule(client *http.Client, opts options) (map[string]string, error) {
	if isURL(opts.module) {
		scheme, _, _ := strings.Cut(opts.module, "://")
		if !strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https") {
			return nil, errors.New("模块 URL 仅支持 HTTP 或 HTTPS")
		}
		body, err := fetch(client, opts.module, opts.retries, opts.retryWait)
		if err != nil {
			return nil, fmt.Errorf("下载模块失败: %w", err)
		}
		return parseHosts(body)
	}
	data, err := os.ReadFile(opts.module)
	if err != nil {
		return nil, fmt.Errorf("读取模块文件失败: %w", err)
	}
	return parseHosts(string(data))
}

func sameFile(a, b string) bool {
	if a == "" || isURL(a) {
		return false
	}
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if opts.showVersion {
		fmt.Fprintln(stdout, versionLine(version, commit, date))
		return 0
	}

	client := &http.Client{Timeout: opts.timeout}
	decoded, err := readInput(client, opts)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	var total, replaced, rules int
	if opts.module != "" {
		hosts, err := readModule(client, opts)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		rules = len(hosts)
		decoded, total, replaced = mapNodes(decoded, hosts)
	}
	if opts.output != "" {
		if sameFile(opts.input, opts.output) || sameFile(opts.module, opts.output) {
			fmt.Fprintln(stderr, "error: 输出文件不能覆盖输入或模块文件")
			return 2
		}
		if err := writeToFile(opts.output, decoded); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
	} else if opts.module == "" && opts.input == "" {
		fmt.Fprintln(stdout, decoded)
	} else {
		fmt.Fprint(stdout, decoded)
	}
	if opts.module != "" {
		fmt.Fprintf(stderr, "模块有效映射规则：%d 条\n节点总数：%d\n成功替换：%d\n未匹配：%d\n", rules, total, replaced, total-replaced)
		if replaced == 0 {
			fmt.Fprintln(stderr, "警告：模块未匹配到任何 SS 节点，已保留原文")
		}
	}
	return 0
}

# url-b64-decode

一个自用的 Go 命令行工具。默认 GET 指定 URL，将**纯 Base64 编码的响应体**解码为 UTF-8 文本并打印到 stdout。支持本地文本输入和可选的域名映射模块。仅使用 Go 标准库。

## 功能特性

- 自动兼容两种 base64 变体：先尝试标准编码（`StdEncoding`），失败后再试 URL-safe 编码（`URLEncoding`）
- 自动去除响应体首尾空白（兼容尾部换行）
- 校验解码结果为合法 UTF-8，避免输出乱码二进制
- 带超时控制与失败重试
- 用 `-i/--input` 直接读取本地文本，跳过下载和解码
- 用 `-m/--module` 加载本地或在线映射模块
- 可用 `-o/--output` 将解码结果保存到文件
- 所有选项均支持短参数与长参数（如 `-t` 与 `--timeout`）
- 成功时 stdout 只输出解码结果，方便管道（`|`）串接；所有错误信息走 stderr

## 环境要求

- Go 1.26+（仅标准库，无其他依赖）

## 安装

预编译二进制见 [GitHub Releases](https://github.com/wikibu/url-b64-decode/releases)：下载对应平台/架构的压缩包（Linux、macOS 为 `.tar.gz`，Windows 为 `.zip`），解包后将二进制放入 PATH 即可。

## 构建

```bash
go build          # 产出 ./url-b64-decode 二进制
```

## 使用方法

```
用法: url-b64-decode [选项] <URL>
      url-b64-decode [选项] -i <文件>

选项:
  -i, --input file           读取已解码的 UTF-8 文本，与 URL 二选一
  -m, --module URL或文件     加载可选的域名映射模块，统计写入 stderr
  -t, --timeout duration     单次请求超时（默认 10s）
  -r, --retries int          网络错误与 5xx 重试次数（默认 3）
  -w, --retry-wait duration  重试间隔（默认 1s）
  -o, --output file          将结果保存到文件，stdout 保持为空
  -v, --version              显示版本信息并退出
```

短参数与长参数等价，同时给出时最后一个生效。所有选项都应放在输入 URL 之前。

示例：

```bash
# 基本用法
url-b64-decode https://example.com/data.b64

# 管道使用（成功时 stdout 只有解码结果）
url-b64-decode https://example.com/config.b64 | jq .

# 将解码结果保存到文件（stdout 不再打印）
url-b64-decode -o result.txt https://example.com/data.b64

# 自定义超时与重试（长短参数可混用）
url-b64-decode -t 30s --retries 5 -w 2s https://example.com/data.b64
```

## 可选的域名映射模块

用 `-m` 指定规则文件或 HTTP(S) 地址。模块是 UTF-8 文本，文件扩展名不限。将以下规则保存为 `mapping.ini` 即可在本地使用。

```ini
[Host]
old.example = new.example
```

对已解码的本地文本应用映射规则。

```text
url-b64-decode -i input.txt -m mapping.ini -o result.txt
```

也可以在下载并解码后应用在线规则。使用时替换两个示例地址。

```text
url-b64-decode -m https://example.org/mapping.ini -o result.txt https://example.org/data.b64
```

### 规则与输出

- 模块兼容 BOM、CRLF 和 LF。只解析 `[Host]`，忽略元信息、空行、以 `#`、`;`、`//` 开头的注释和其他段，不执行脚本。请只使用可信来源的规则。
- 规则格式为 `old.example = new.example`。两端须为由至少两个标签组成的 ASCII 域名，不接受通配符、IP、端口或 URL。无效规则会报告行号并停止输出。忽略同域名规则，重复来源使用最后一条有效映射。
- 每行一个节点。按完整域名匹配，忽略大小写，每个节点只替换一次。仅处理 `ss://用户信息@服务器:端口` 中显式给出的服务器。保留用户信息、端口、路径、插件、URL 编码、备注、行序和换行。未匹配的行、整段编码的旧式 SS 链接及其他协议原样保留。
- 启用模块时，stderr 显示有效映射数、节点总数、成功替换数和未匹配数。节点总数只统计以 `ss://` 开头的行。没有任何匹配时会警告并输出原文，退出码为 0。模块缺少规则、读取或解析失败时退出码为 1，不写出结果。
- 指定 `-o` 会覆盖已有输出文件，stdout 保持为空。输出文件不能与输入文件或本地模块相同。省略 `-o` 时，原有 URL 解码模式仍会追加一个换行，使用 `-i` 或 `-m` 时按原文保留末尾换行。

## 重试语义

输入 URL 和在线模块共用超时与重试参数，分别计算请求次数。

| 情况 | 行为 |
|------|------|
| 网络错误、超时、5xx | 重试，总尝试次数 = `-r/--retries` + 1，间隔 `-w/--retry-wait` |
| 4xx | **立即失败，不重试**（客户端错误重试无意义） |
| 负数 `-r/--retries` | 钳制为 0（只请求一次） |

## 退出码

| 退出码 | 含义 |
|--------|------|
| 0 | 成功 |
| 1 | 运行错误（请求失败、无效 base64、非 UTF-8 内容等） |
| 2 | 参数错误（如同时指定 URL 和 `-i`） |

为避免泄露凭据，命令行的请求和解码错误不回显 URL 或响应正文。

## 项目结构

单模块单文件实现，测试与实现分离：

```
├── main.go           # 下载、解码、模块解析、节点替换与 CLI
├── main_test.go      # 测试（httptest 真实本地服务器，不 mock http.Client）
├── go.mod            # 模块 url-b64-decode
└── docs/superpowers/
    ├── specs/        # 设计文档
    └── plans/        # 实现计划
```

核心函数：

- `decodeBase64UTF8(raw)` — 去首尾空白后解码（先 Std 后 URL-safe），并校验 UTF-8 合法性
- `fetch(client, url, retries, retryWait)` — 带重试的 GET，返回 2xx 响应体
- `parseFlags(args, out)` — flag 解析（短/长参数绑定同一变量），返回 `options`
- `writeToFile(path, content)` — 将解码结果写入文件（`-o/--output`）
- `readInput` / `readModule` — 按参数读取输入和模块
- `parseHosts` / `mapNodes` — 提取域名规则并逐行替换服务器
- `run` / `main` — 串接各层并设置退出码

## 开发

开发流程为 TDD：先加失败测试，再改实现。

```bash
go test ./... -count=1                   # 运行全部测试（-count=1 跳过缓存）
go test -run TestDecodeBase64UTF8 -v     # 运行单个测试函数
go test -run 'TestFetch/4xx' -v          # 运行单个子测试（子测试名中空格用下划线）
go vet ./...                             # 静态检查
```

## 文档

- 设计文档：[docs/superpowers/specs/2026-07-26-url-b64-decode-design.md](docs/superpowers/specs/2026-07-26-url-b64-decode-design.md)
- 实现计划：[docs/superpowers/plans/2026-07-26-url-b64-decode.md](docs/superpowers/plans/2026-07-26-url-b64-decode.md)

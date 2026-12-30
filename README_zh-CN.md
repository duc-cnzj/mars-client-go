# mars-client-go

<div align="center">

[English](README.md) | 简体中文

</div>

mars 的 Go 客户端 SDK（`github.com/duc-cnzj/mars-client-go/v6`）。提供两套共享同一批 proto 生成类型的客户端：

- **HTTP/JSON SDK**（`http`）：全部 18 个 service —— unary 调用、server-streaming（SSE/NDJSON），
  以及 HTTP 特有的 multipart 上传 / 二进制下载 / 从 pod 复制文件路由。
- **WebSocket SDK**（`ws`）：容器终端双向实时交互（唯一对外入口 `OpenTerminal`）。

## 传输方式

| 维度 | HTTP SDK | WebSocket SDK |
|---|---|---|
| 传输 | HTTP/1.1 JSON（mars HTTP 网关） | WebSocket（binary protobuf 帧） |
| 客户端 | `http.NewClient(baseURL, opts...)` | `ws.NewClient(url, opts...)` |
| 访问器 | `cli.Namespace().List(ctx, req)` | `cli.OpenTerminal(ctx, container)` 终端入口 |
| 流式 | server-streaming → SSE/NDJSON | 双向 protobuf 帧（容器终端） |
| 需要的服务端端口 | mars 网关端口（如 `:4000`） | mars 网关 WebSocket 端点（如 `:4000/ws`） |

HTTP SDK 每个 service 一个访问器（共 18 个）：
`Auth/Repo/Changelog/Cluster/Container/Event/AccessToken/File/Git/Hibernate/Metrics/Namespace/Picture/Project/Version/Endpoint/Settings/User`。

### HTTP 特有方法

| 方法 | HTTP 路由 | 说明 |
|---|---|---|
| `FileAPI.UploadFile` | `POST /api/files` | multipart 上传，返回文件 ID |
| `FileAPI.DownloadFile` | `GET /api/download_file/{id}` | 二进制下载，返回流与元信息 |
| `FileAPI.CopyFromPod` | `POST /api/copy_from_pod` | 从 pod 复制文件到调用方 |

### HTTP/JSON 未暴露的方法

| 方法 | 流类型 | 原因 |
|---|---|---|
| `Container.Exec` | bidi | HTTP/JSON 无法表达；请用 WebSocket 终端（`ws.OpenTerminal`） |
| `Container.StreamCopyToPod` | client | HTTP/JSON 无法表达 |
| `Project.Apply` | server | proto 无 `google.api.http` 注解；请用 `Project.WebApply` / `Project.WebApplyByName` |

## 安装

```bash
go get -u github.com/duc-cnzj/mars-client-go/v6/http
go get -u github.com/duc-cnzj/mars-client-go/v6/ws
```

需要 Go 1.21+。

## HTTP 用法

```go
package main

import (
	"context"
	"time"

	"github.com/duc-cnzj/mars-client-go/v6/http"
	"github.com/duc-cnzj/mars-client-go/v6/proto/namespace"
)

func main() {
	c, err := http.NewClient("http://127.0.0.1:4000",
		http.WithAuth("admin", "123456"), // 构造时登录，并默认开启 401 自动续期
		http.WithTimeout(30*time.Second),
	)
	if err != nil {
		panic(err)
	}
	defer c.Close()

	ns, err := c.Namespace().List(context.Background(), &namespace.ListRequest{})
	if err != nil {
		panic(err)
	}
	_ = ns
}
```

### HTTP 选项

| 选项 | 说明 |
|---|---|
| `WithAuth(username, password)` | 构造时通过 `POST /api/auth/login` 换取 token，并默认开启 401 自动续期（优先 refresh token 轮换，失效/旧服务端回退重新登录） |
| `WithBearerToken(token)` | 直接注入已签发 token（自动补 `Bearer` 前缀） |
| `WithTokenAutoRefresh()` | 兼容旧调用保留：WithAuth 已默认开启自动续期，无需显式传；Login/Exchange/Refresh/Logout 自身 401 原样返回 |
| `WithHTTPClient(hc)` | 替换底层 `*http.Client`（可注入自定义 Transport） |
| `WithHeader(key, value)` | 给每个请求附加自定义 header（构造期注入、之后不可变）；同名 header 按 Set 语义覆盖 SDK 自动生成的 `Content-Type`/`Accept`/`Authorization`（最后应用），空 key 忽略。适合透传 `X-Request-ID` 等链路头 |
| `WithHeaders(headers)` | 批量附加自定义 header，语义与 `WithHeader` 相同 |
| `WithTimeout(d)` | 设置底层 `http.Client` 的整体超时 |
| `WithTracer()` | 接入 OpenTelemetry，请求携带链路追踪（底层用 otelhttp 包装 Transport） |

运行期替换 token：`c.SetBearerToken("...")`。

### 错误处理

网关返回的错误携带兼容 `google.rpc.Status` 的错误码，SDK 将其还原为 `codes.Error`，可用
`status.Code(err)` 判断（如 `codes.NotFound`、`codes.Unauthenticated`）。

### Server-streaming

带 `google.api.http` 注解的 server-streaming 方法由网关输出为 NDJSON（`{"result": <msg>}`）或标准
SSE（`data: {...}`），SDK 透明兼容两种格式：

```go
stream, err := c.Container().StreamContainerLog(ctx, &container.StreamContainerLogRequest{...})
if err != nil {
	panic(err)
}
defer stream.Close()
for {
	msg, err := stream.Recv() // io.EOF 表示流正常结束
	if err != nil {
		if errors.Is(err, io.EOF) {
			break
		}
		panic(err)
	}
	_ = msg
}
```

## WebSocket SDK

WebSocket SDK 只聚焦一个核心场景：**在指定容器内打开交互式 shell 并读写**。对外只暴露一个入口
`OpenTerminal` —— 连接、鉴权、生成 sessionID、打开 shell、处理鉴权竞态均由内部完成，调用方只需
拿到可读写的 `Terminal`。端点 `ws(s)://<host>/ws`，用与 HTTP SDK 相同的 JWT 鉴权。

```go
cli, err := ws.NewClient("ws://127.0.0.1:4000/ws", ws.WithAuth("admin", "123456"))
if err != nil {
	panic(err)
}
defer cli.Close()

ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
defer cancel()
term, err := cli.OpenTerminal(ctx, &websocket.Container{Namespace: "ns", Pod: "p", Container: "c"})
if err != nil {
	panic(err)
}
defer term.Close()

// 数据面：一次调用接好 stdin→远端、远端→stdout、远端→toast 三通道（默认 raw 模式）。
// 返回的 stop 停止转发并恢复本地终端设置，必须 defer。
stop := term.Pump(os.Stdin,
	func(d []byte) { _, _ = os.Stdout.Write(d) },
	func(d []byte) { /* 带外消息（toast） */ },
)
defer stop()

// 控制面：自动跟随本地终端窗口尺寸变化。
term.AutoHandleWindowSize()

// 会话结束（进程退出 / 被踢 / 主动 Close）
<-term.Done()
```

**raw 模式（默认开启）**：`Pump` 默认把本地终端切到 raw 模式（关闭本地行缓冲与回显，每个按键字节
即时透传给远端 shell）。代价是 raw 模式下 Ctrl+C 只是透传给远端 shell 的 `0x03` 字节——退出请用
远端 `exit` 命令而非本地 Ctrl+C。可用 `ws.WithRawMode(false)` 回到 canonical 模式。`stop` 会自动恢复
本地终端设置。

- `Client` 后台协程保活，断线按退避策略自动重连并重新鉴权；`Close()` 幂等。
- `Terminal` 抽象：`Pump(in, stdout, toast, opts...)`、`AutoHandleWindowSize()`、`Write`、`Resize`、
  `Stdout`、`Toast`、`Done`、`Close`、`ID`。

### WebSocket 选项

| 选项 | 说明 |
|---|---|
| `WithBearerToken(token)` | 直接注入已签发 JWT；连接时发 HandleAuthorize |
| `WithAuth(user, pass)` | 连接时经 HTTP SDK 登录换 token，每次重连自动续期 |
| `WithTokenProvider(fn)` | 自定义 token 来源（缓存、OIDC exchange 等），最灵活 |
| `WithHTTPClient(hc)` | 注入仅供 `WithAuth` 登录使用的底层 `*http.Client` |
| `WithDialer(d)` | 注入自定义 ws dialer（TLS/代理/握手超时） |
| `WithReconnectBackoff(b)` | 自定义重连退避策略 |

## 示例

可运行示例见 [`examples/http`](examples/http) 与 [`examples/ws`](examples/ws)。`examples/http` 默认连接
`:4000` 的网关端口（`mars serve` 的 `app_port` 默认 `:6000`，`:4000` 常见于本地 port-forward 或
docker 端口映射）。

## 质量校验

```bash
go build ./...
go vet ./...
go test ./... -race -count=1
```

## License

见 [LICENSE](LICENSE)。

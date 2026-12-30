# mars-client-go

<div align="center">

English | [简体中文](README_zh-CN.md)

</div>

Go client SDK for mars (`github.com/duc-cnzj/mars-client-go/v6`). It ships two clients that share the
same proto-generated types:

- **HTTP/JSON SDK** (`http`): all 18 services — unary calls, server-streaming (SSE/NDJSON), plus the
  HTTP-only multipart upload / binary download / copy-from-pod routes.
- **WebSocket SDK** (`ws`): bidirectional, real-time container terminal access (`OpenTerminal`).

## Transports

| Dimension | HTTP SDK | WebSocket SDK |
|---|---|---|
| Transport | HTTP/1.1 JSON (mars HTTP gateway) | WebSocket (binary protobuf frames) |
| Client | `http.NewClient(baseURL, opts...)` | `ws.NewClient(url, opts...)` |
| Accessor | `cli.Namespace().List(ctx, req)` | `cli.OpenTerminal(ctx, container)` terminal entry point |
| Streaming | server-streaming → SSE/NDJSON | bidi protobuf frames (container terminal) |
| Server needed | mars gateway port (e.g. `:4000`) | mars gateway WebSocket endpoint (e.g. `:4000/ws`) |

The HTTP SDK exposes one accessor per service (18 in total):
`Auth/Repo/Changelog/Cluster/Container/Event/AccessToken/File/Git/Hibernate/Metrics/Namespace/Picture/Project/Version/Endpoint/Settings/User`.

### HTTP-only capabilities

| Method | HTTP route | Notes |
|---|---|---|
| `FileAPI.UploadFile` | `POST /api/files` | multipart upload, returns a file ID |
| `FileAPI.DownloadFile` | `GET /api/download_file/{id}` | binary download, returns a stream plus metadata |
| `FileAPI.CopyFromPod` | `POST /api/copy_from_pod` | copy a file from a pod to the caller |

### Methods not exposed over HTTP/JSON

| Method | Streaming kind | Why |
|---|---|---|
| `Container.Exec` | bidi | unrepresentable in HTTP/JSON; use the WebSocket terminal (`ws.OpenTerminal`) |
| `Container.StreamCopyToPod` | client | unrepresentable in HTTP/JSON |
| `Project.Apply` | server | proto has no `google.api.http` annotation; use `Project.WebApply` / `Project.WebApplyByName` |

## Installation

```bash
go get -u github.com/duc-cnzj/mars-client-go/v6/http
go get -u github.com/duc-cnzj/mars-client-go/v6/ws
```

Requires Go 1.21+.

## HTTP usage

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
		http.WithAuth("admin", "123456"), // logs in at construction; auto-renews on 401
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

### HTTP options

| Option | Effect |
|---|---|
| `WithAuth(username, password)` | Exchange credentials for a token via `POST /api/auth/login` at construction time; auto-renewal on 401 is enabled by default (prefers refresh-token rotation, falls back to re-login when the refresh token is invalid or the server is old) |
| `WithBearerToken(token)` | Inject an already-issued token directly (the `Bearer` prefix is added automatically) |
| `WithTokenAutoRefresh()` | Kept for backward compatibility: WithAuth already enables auto-renewal by default, so this option is not required; a 401 from Login/Exchange/Refresh/Logout itself is returned as-is |
| `WithHTTPClient(hc)` | Replace the underlying `*http.Client` (useful for injecting a custom transport) |
| `WithHeader(key, value)` | Attach a custom header to every request (injected at construction time, immutable afterwards); a same-named header overrides the SDK's automatic `Content-Type`/`Accept`/`Authorization` (Set semantics, applied last); an empty key is ignored. Handy for correlation IDs such as `X-Request-ID` or for passing headers through to your business logic |
| `WithHeaders(headers)` | Attach a batch of custom headers, same semantics as `WithHeader` |
| `WithTimeout(d)` | Set the overall timeout of the underlying http.Client |
| `WithTracer()` | Wire up OpenTelemetry; requests carry traces (the Transport is wrapped with otelhttp under the hood) |

Replacing the token at runtime: `c.SetBearerToken("...")`.

### Error handling

Errors from the gateway carry a `google.rpc.Status`-compatible code, restored to a `codes.Error` so
you can branch on `status.Code(err)` (e.g. `codes.NotFound`, `codes.Unauthenticated`).

### Server-streaming

Server-streaming methods carrying a `google.api.http` annotation are emitted by the gateway as NDJSON
(`{"result": <msg>}`) or standard SSE (`data: {...}`); the SDK accepts both formats transparently:

```go
stream, err := c.Container().StreamContainerLog(ctx, &container.StreamContainerLogRequest{...})
if err != nil {
	panic(err)
}
defer stream.Close()
for {
	msg, err := stream.Recv() // io.EOF = clean end of stream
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

The WebSocket SDK targets one core scenario: **spawning an interactive shell inside a given container
and reading from / writing to it**. It exposes a single entry point, `OpenTerminal` — connecting,
authenticating, generating the sessionID, opening the shell and handling the auth race are all
handled internally, so the caller only receives a readable/writable `Terminal`. The endpoint is
`ws(s)://<host>/ws`, authenticated with the same JWT used by the HTTP SDK.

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

// Data plane: one call wires up all three channels — stdin→remote, remote→stdout, and
// remote→toast (raw mode by default). The returned stop halts forwarding and restores the
// local terminal, so it must be deferred.
stop := term.Pump(os.Stdin,
	func(d []byte) { _, _ = os.Stdout.Write(d) },
	func(d []byte) { /* out-of-band messages (toast) */ },
)
defer stop()

// Control plane: automatically follow local terminal window-size changes.
term.AutoHandleWindowSize()

// Session ends (process exit / kicked / explicit Close)
<-term.Done()
```

**Raw mode (on by default)**: `Pump` switches the local terminal to raw mode by default (disabling
local line buffering and echo, so every keystroke byte is passed straight through to the remote
shell). The trade-off is that in raw mode Ctrl+C is just a `0x03` byte forwarded to the remote shell
— exit with the remote `exit` command rather than local Ctrl+C. Use `ws.WithRawMode(false)` to fall
back to canonical mode. `stop` restores the local terminal settings automatically.

- `Client` keeps a background goroutine alive, reconnecting and re-authenticating with a backoff
  strategy on disconnect; `Close()` is idempotent.
- The `Terminal` abstraction: `Pump(in, stdout, toast, opts...)`, `AutoHandleWindowSize()`, `Write`,
  `Resize`, `Stdout`, `Toast`, `Done`, `Close`, `ID`.

### WebSocket options

| Option | Notes |
|---|---|
| `WithBearerToken(token)` | Inject an already-issued JWT; HandleAuthorize is sent on connect |
| `WithAuth(user, pass)` | Log in through the HTTP SDK on connect to obtain a token, auto-renewed on every reconnect |
| `WithTokenProvider(fn)` | Custom token source — the most flexible option (caching, OIDC exchange, etc.) |
| `WithHTTPClient(hc)` | Injects the underlying `*http.Client` used solely for the `WithAuth` login |
| `WithDialer(d)` | Inject a custom ws dialer (TLS/proxy/handshake timeout) |
| `WithReconnectBackoff(b)` | Custom backoff strategy for reconnects |

## Examples

Fully runnable examples live in [`examples/http`](examples/http) and [`examples/ws`](examples/ws).
`examples/http` connects to the gateway on `:4000` by default (`mars serve`'s `app_port` defaults to
`:6000`, while `:4000` is typical for a local port-forward or docker port mapping).

## Quality assurance

```bash
go build ./...
go vet ./...
go test ./... -race -count=1
```

## License

See [LICENSE](LICENSE).

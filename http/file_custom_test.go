package http

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// errTransport 是固定返回错误的 RoundTripper，用于确定性地触发 hc.Do 的网络错误分支。
type errTransport struct{ err error }

func (t errTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, t.err }

// errReader 让 io.Copy / io.ReadAll 读文件时失败，用于触发上传流复制错误分支。
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// badBaseClient 返回 baseURL 含空格的客户端：URL 构造必然失败（NewRequestWithContext error）。
func badBaseClient(t *testing.T) *Client {
	t.Helper()
	cli, err := NewClient("http://exa mple.com")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

// netErrClient 返回 hc.Do 必然失败的客户端（自定义 RoundTripper 返回错误）。
func netErrClient(t *testing.T) *Client {
	t.Helper()
	cli, err := NewClient("http://example.com",
		WithHTTPClient(&http.Client{Transport: errTransport{err: errors.New("boom")}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

// UploadFile 错误分支 -------------------------------------------------

// URL 构造失败：baseURL 非法 → NewRequestWithContext error。
func TestFileSvc_UploadFile_BadURL(t *testing.T) {
	_, err := badBaseClient(t).File().UploadFile(context.Background(), "a.txt", strings.NewReader("x"))
	if err == nil {
		t.Fatal("want error")
	}
}

// 网络错误：hc.Do 失败。
func TestFileSvc_UploadFile_NetworkError(t *testing.T) {
	_, err := netErrClient(t).File().UploadFile(context.Background(), "a.txt", strings.NewReader("x"))
	if err == nil {
		t.Fatal("want error")
	}
}

// 源 reader 报错：multipart 复制文件内容失败 → io.Copy error。
func TestFileSvc_UploadFile_CopyError(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("不应到达服务端")
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	_, err = cli.File().UploadFile(context.Background(), "a.txt", errReader{err: errors.New("read boom")})
	if err == nil {
		t.Fatal("want error")
	}
}

// 带 token：Authorization 头正确注入（UploadFile token 分支）。
func TestFileSvc_UploadFile_WithToken(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.SetBearerToken("tok")
	if _, err := cli.File().UploadFile(context.Background(), "a.txt", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
}

// 服务端返回非 201：gateway 错误体 → codes.Error；非 gateway 兜底 → unexpected status。
func TestFileSvc_UploadFile_NonCreated(t *testing.T) {
	t.Run("gateway错误体还原为codes.Error", func(t *testing.T) {
		srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":5,"message":"not found"}`))
		})
		cli, err := NewClient(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer cli.Close()
		_, err = cli.File().UploadFile(context.Background(), "a.txt", strings.NewReader("x"))
		if status.Code(err) != codes.NotFound {
			t.Errorf("code = %v, want NotFound", status.Code(err))
		}
	})

	t.Run("code为0的body走unexpected兜底", func(t *testing.T) {
		// {"code":0} 被 parseGatewayError 判为非法错误体 → 走到 errFromStatus 的兜底分支。
		srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":0,"message":"boom"}`))
		})
		cli, err := NewClient(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer cli.Close()
		_, err = cli.File().UploadFile(context.Background(), "a.txt", strings.NewReader("x"))
		if err == nil || !strings.Contains(err.Error(), "unexpected status") {
			t.Errorf("err = %v, want unexpected status 兜底", err)
		}
	})
}

// 服务端返回 200（而非 201）：也应视为成功并解析 body（状态码判定回归）。
func TestFileSvc_UploadFile_200(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":42}`))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	out, err := cli.File().UploadFile(context.Background(), "a.txt", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("200 响应不应报错: %v", err)
	}
	if out == nil || out.ID != 42 {
		t.Fatalf("out = %+v, want id=42", out)
	}
}

// 服务端 201 但 body 不是合法 JSON：json.Unmarshal error。
func TestFileSvc_UploadFile_BadJSON(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`not-json`))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if _, err := cli.File().UploadFile(context.Background(), "a.txt", strings.NewReader("x")); err == nil {
		t.Fatal("want error")
	}
}

// DownloadFile 错误分支 -------------------------------------------------

// URL 构造失败。
func TestFileSvc_DownloadFile_BadURL(t *testing.T) {
	if _, _, err := badBaseClient(t).File().DownloadFile(context.Background(), 1); err == nil {
		t.Fatal("want error")
	}
}

// 网络错误。
func TestFileSvc_DownloadFile_NetworkError(t *testing.T) {
	if _, _, err := netErrClient(t).File().DownloadFile(context.Background(), 1); err == nil {
		t.Fatal("want error")
	}
}

// 服务端 4xx：errFromStatus 还原错误。
func TestFileSvc_DownloadFile_ServerError(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":5,"message":"no such file"}`))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if _, _, err := cli.File().DownloadFile(context.Background(), 99); status.Code(err) != codes.NotFound {
		t.Errorf("code = %v, want NotFound", status.Code(err))
	}
}

// 带 token。
func TestFileSvc_DownloadFile_WithToken(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte("data"))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.SetBearerToken("tok")
	rc, _, err := cli.File().DownloadFile(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
}

// CopyFromPod 错误分支 -------------------------------------------------

// URL 构造失败。
func TestFileSvc_CopyFromPod_BadURL(t *testing.T) {
	req := &CopyFromPodRequest{Namespace: "n", Pod: "p", Container: "c", FilePath: "/x"}
	if _, _, err := badBaseClient(t).File().CopyFromPod(context.Background(), req); err == nil {
		t.Fatal("want error")
	}
}

// 网络错误。
func TestFileSvc_CopyFromPod_NetworkError(t *testing.T) {
	req := &CopyFromPodRequest{Namespace: "n", Pod: "p", Container: "c", FilePath: "/x"}
	if _, _, err := netErrClient(t).File().CopyFromPod(context.Background(), req); err == nil {
		t.Fatal("want error")
	}
}

// 服务端 4xx。
func TestFileSvc_CopyFromPod_ServerError(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":3,"message":"bad req"}`))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	req := &CopyFromPodRequest{Namespace: "n", Pod: "p", Container: "c", FilePath: "/x"}
	if _, _, err := cli.File().CopyFromPod(context.Background(), req); status.Code(err) != codes.InvalidArgument {
		t.Errorf("code = %v, want InvalidArgument", status.Code(err))
	}
}

// 带 token。
func TestFileSvc_CopyFromPod_WithToken(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		_, _ = w.Write([]byte("data"))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.SetBearerToken("tok")
	req := &CopyFromPodRequest{Namespace: "n", Pod: "p", Container: "c", FilePath: "/x"}
	rc, _, err := cli.File().CopyFromPod(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
}

// 服务端返回 Content-Disposition：下载元信息解析 filename（CopyFromPod 侧 CD 分支）。
func TestFileSvc_CopyFromPod_ContentDisposition(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="b.txt"`)
		_, _ = w.Write([]byte("data"))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	req := &CopyFromPodRequest{Namespace: "n", Pod: "p", Container: "c", FilePath: "/x"}
	rc, info, err := cli.File().CopyFromPod(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if info.Filename != "b.txt" {
		t.Errorf("filename = %q, want b.txt", info.Filename)
	}
}

// 下载无 Content-Disposition 头：Filename 保持空，不应 panic。
func TestFileSvc_DownloadFile_NoContentDisposition(t *testing.T) {
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("data"))
	})
	cli, err := NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	rc, info, err := cli.File().DownloadFile(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if info.Filename != "" {
		t.Errorf("filename = %q, want empty", info.Filename)
	}
	if _, err := io.Copy(io.Discard, rc); err != nil {
		t.Fatal(err)
	}
}

// 自动续期：401 时用 refresh token 轮换并重放请求（UploadFile 需保留 multipart body）。

// UploadFile 401 → refresh → 重建 body 重试成功。
func TestFileSvc_UploadFile_AutoRefreshRetry(t *testing.T) {
	var logins, refreshes int
	var retryBody string
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			logins++
			_, _ = w.Write([]byte(`{"token":"t1","refreshToken":"r1"}`))
		case "/api/auth/refresh":
			refreshes++
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"r1"`) {
				t.Errorf("refresh body = %q, want 含 r1", string(b))
			}
			_, _ = w.Write([]byte(`{"token":"t2","refreshToken":"r2"}`))
		case "/api/files":
			if r.Header.Get("Authorization") != "Bearer t2" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":16,"message":"unauthenticated"}`))
				return
			}
			b, _ := io.ReadAll(r.Body)
			retryBody = string(b)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":7}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	cli, err := NewClient(srv.URL, WithAuth("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.setToken("stale")

	out, err := cli.File().UploadFile(context.Background(), "a.txt", strings.NewReader("content"))
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != 7 {
		t.Errorf("id = %d, want 7", out.ID)
	}
	if logins != 1 || refreshes != 1 {
		t.Errorf("logins=%d refreshes=%d, want 1/1", logins, refreshes)
	}
	if !strings.Contains(retryBody, "content") {
		t.Errorf("重试 body 丢了文件内容: %q", retryBody)
	}
	if cli.refreshTokenValue != "r2" {
		t.Errorf("refreshTokenValue = %q, want r2", cli.refreshTokenValue)
	}
}

// DownloadFile 401 → refresh → 重试成功。
func TestFileSvc_DownloadFile_AutoRefreshRetry(t *testing.T) {
	var refreshes int
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			_, _ = w.Write([]byte(`{"token":"t1","refreshToken":"r1"}`))
		case "/api/auth/refresh":
			refreshes++
			_, _ = w.Write([]byte(`{"token":"t2","refreshToken":"r2"}`))
		case "/api/download_file/3":
			if r.Header.Get("Authorization") != "Bearer t2" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":16,"message":"unauthenticated"}`))
				return
			}
			w.Header().Set("Content-Disposition", `attachment; filename="f.txt"`)
			_, _ = w.Write([]byte("payload"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	cli, err := NewClient(srv.URL, WithAuth("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.setToken("stale")

	rc, info, err := cli.File().DownloadFile(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	body, _ := io.ReadAll(rc)
	if string(body) != "payload" {
		t.Errorf("body = %q, want payload", string(body))
	}
	if info.Filename != "f.txt" {
		t.Errorf("filename = %q, want f.txt", info.Filename)
	}
	if refreshes != 1 {
		t.Errorf("refreshes = %d, want 1", refreshes)
	}
}

// CopyFromPod 401 → refresh → 重试时 JSON body 原样保留。
func TestFileSvc_CopyFromPod_AutoRefreshRetry(t *testing.T) {
	var refreshes int
	var retryBody string
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			_, _ = w.Write([]byte(`{"token":"t1","refreshToken":"r1"}`))
		case "/api/auth/refresh":
			refreshes++
			_, _ = w.Write([]byte(`{"token":"t2","refreshToken":"r2"}`))
		case "/api/copy_from_pod":
			if r.Header.Get("Authorization") != "Bearer t2" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":16,"message":"unauthenticated"}`))
				return
			}
			b, _ := io.ReadAll(r.Body)
			retryBody = string(b)
			_, _ = w.Write([]byte("data"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	cli, err := NewClient(srv.URL, WithAuth("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.setToken("stale")

	req := &CopyFromPodRequest{Namespace: "n", Pod: "p", Container: "c", FilePath: "/x"}
	rc, _, err := cli.File().CopyFromPod(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if refreshes != 1 {
		t.Errorf("refreshes = %d, want 1", refreshes)
	}
	for _, want := range []string{`"namespace":"n"`, `"pod":"p"`, `"container":"c"`, `"filepath":"/x"`} {
		if !strings.Contains(retryBody, want) {
			t.Errorf("重试 body = %q, want 含 %s", retryBody, want)
		}
	}
}

// 续期失败（refresh 与回退登录都失败）：直接返回错误，不再重放原请求。
func TestFileSvc_DoFileRequest_RefreshFails(t *testing.T) {
	var logins, refreshes, fileCalls int
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			logins++
			if logins == 1 {
				_, _ = w.Write([]byte(`{"token":"t1","refreshToken":"r1"}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":16,"message":"bad credentials"}`))
		case "/api/auth/refresh":
			refreshes++
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":16,"message":"refresh invalid"}`))
		case "/api/files":
			fileCalls++
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":16,"message":"unauthenticated"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	cli, err := NewClient(srv.URL, WithAuth("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.setToken("stale")

	_, err = cli.File().UploadFile(context.Background(), "a.txt", strings.NewReader("x"))
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("code = %v, want Unauthenticated", status.Code(err))
	}
	if refreshes != 1 || logins != 2 {
		t.Errorf("refreshes=%d logins=%d, want 1/2", refreshes, logins)
	}
	if fileCalls != 1 {
		t.Errorf("fileCalls = %d, want 1（续期失败不应重放）", fileCalls)
	}
}

// 续期成功但重放仍返回 401：只重放一次，第二次原样返回错误。
func TestFileSvc_DoFileRequest_RetryStillUnauthenticated(t *testing.T) {
	var logins, refreshes, fileCalls int
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			logins++
			_, _ = w.Write([]byte(`{"token":"t1","refreshToken":"r1"}`))
		case "/api/auth/refresh":
			refreshes++
			_, _ = w.Write([]byte(`{"token":"t2","refreshToken":"r2"}`))
		case "/api/files":
			fileCalls++
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":16,"message":"still unauthorized"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	cli, err := NewClient(srv.URL, WithAuth("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.setToken("stale")

	_, err = cli.File().UploadFile(context.Background(), "a.txt", strings.NewReader("x"))
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("code = %v, want Unauthenticated", status.Code(err))
	}
	if logins != 1 || refreshes != 1 {
		t.Errorf("logins=%d refreshes=%d, want 1/1（不得无限重试）", logins, refreshes)
	}
	if fileCalls != 2 {
		t.Errorf("fileCalls = %d, want 2（首次 + 重放一次）", fileCalls)
	}
}

// WithAuth 下非 401 错误不触发续期。
func TestFileSvc_DoFileRequest_NonAuthErrorNoRefresh(t *testing.T) {
	var logins, refreshes int
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/login":
			logins++
			_, _ = w.Write([]byte(`{"token":"t1","refreshToken":"r1"}`))
		case "/api/auth/refresh":
			refreshes++
			_, _ = w.Write([]byte(`{"token":"t2","refreshToken":"r2"}`))
		case "/api/copy_from_pod":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":3,"message":"bad req"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	cli, err := NewClient(srv.URL, WithAuth("a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	req := &CopyFromPodRequest{Namespace: "n", Pod: "p", Container: "c", FilePath: "/x"}
	_, _, err = cli.File().CopyFromPod(context.Background(), req)
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("code = %v, want InvalidArgument", status.Code(err))
	}
	if logins != 1 || refreshes != 0 {
		t.Errorf("logins=%d refreshes=%d, want 1/0", logins, refreshes)
	}
}

// 未配置 WithAuth（WithBearerToken）时 401 不尝试续期，原样返回 Unauthenticated。
func TestFileSvc_DoFileRequest_BearerTokenNoRefresh(t *testing.T) {
	var authCalls int
	srv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/auth/") {
			authCalls++
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":16,"message":"unauthenticated"}`))
	})
	cli, err := NewClient(srv.URL, WithBearerToken("tok"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	_, _, err = cli.File().DownloadFile(context.Background(), 1)
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("code = %v, want Unauthenticated", status.Code(err))
	}
	if authCalls != 0 {
		t.Errorf("authCalls = %d, want 0", authCalls)
	}
}

// 401 到达时 token 已被其他请求续期：文件路由不再重复续期，直接用新 token 重放。
func TestFileSvc_DoFileRequest_SkipsRefreshWhenTokenAlreadyRefreshed(t *testing.T) {
	var (
		cli      *Client
		calls    int
		authSeen []string
	)
	rt := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		authSeen = append(authSeen, req.Header.Get("Authorization"))
		if calls == 1 {
			cli.SetBearerToken("fresh") // 模拟其他请求已完成续期
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Body:       io.NopCloser(strings.NewReader(`{"code":16,"message":"unauthenticated"}`)),
				Header:     http.Header{},
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader("data")),
			Header:     http.Header{},
		}, nil
	})
	var err error
	cli, err = NewClient("http://example.com",
		WithHTTPClient(&http.Client{Transport: rt}),
		WithTokenAutoRefresh(),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.username, cli.password = "a", "b"
	cli.SetBearerToken("stale")

	rc, _, err := cli.File().DownloadFile(context.Background(), 1)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	defer rc.Close()
	if calls != 2 {
		t.Errorf("calls = %d, want 2（不得再发 login/refresh 请求）", calls)
	}
	if len(authSeen) != 2 || authSeen[0] != "Bearer stale" || authSeen[1] != "Bearer fresh" {
		t.Errorf("authSeen = %v, want [Bearer stale Bearer fresh]", authSeen)
	}
}

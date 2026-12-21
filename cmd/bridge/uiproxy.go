package main

// ui-proxy 是 codeg Web UI 的本地反向代理，只做一件事：
// 把静态 JS chunk 里的 `?.is_acp_adapter===!0` 改成
// `?.is_acp_adapter!==void 0`，让 custom:* agent 也能显示 ACP 视图。
//
// 背景：codeg-server 0.47.0 对 custom agent 返回 is_acp_adapter=false，
// Web UI 据此隐藏 ACP 控件；server 二进制/静态目录都是 root 所有，当前
// 用户无法直接改。这个代理不需要 root，也不改任何文件：
//
//	bridge ui-proxy -listen 127.0.0.1:18771 -target http://127.0.0.1:3080
//
// 然后把浏览器/SSH 隧道指向 18771 即可。代理支持 WebSocket Upgrade
// （Go httputil.ReverseProxy 原生处理 101），并透传所有其他请求。

import (
	"bytes"
	"crypto/subtle"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	acpFlagOld = "?.is_acp_adapter===!0"
	acpFlagNew = "?.is_acp_adapter!==void 0"
)

func cmdUIProxy(args []string) {
	fs := flag.NewFlagSet("ui-proxy", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:18771", "本地监听地址")
	target := fs.String("target", "http://127.0.0.1:3080", "codeg-server 地址")
	patch := fs.Bool("patch", true, "改写 is_acp_adapter 判断")
	auth := fs.String("auth", os.Getenv("BRIDGE_UI_AUTH"), "HTTP Basic 认证 user:pass（空=不认证；建议仅回环或配合 TLS）")
	fs.Parse(args)

	u, err := url.Parse(*target)
	if err != nil || u.Host == "" {
		fmt.Fprintf(os.Stderr, "ui-proxy: 无效 target %q\n", *target)
		os.Exit(2)
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	baseDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		baseDirector(req)
		// 让上游返回未压缩正文，ModifyResponse 才能安全改写。
		req.Header.Del("Accept-Encoding")
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if !*patch || resp.StatusCode != http.StatusOK ||
			!strings.HasSuffix(resp.Request.URL.Path, ".js") {
			return nil
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		if !bytes.Contains(body, []byte(acpFlagOld)) {
			resp.Body = io.NopCloser(bytes.NewReader(body))
			return nil
		}
		body = bytes.ReplaceAll(body, []byte(acpFlagOld), []byte(acpFlagNew))
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		resp.Header.Set("Cache-Control", "no-store")
		resp.Header.Del("ETag")
		resp.Header.Del("Content-Encoding")
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("ui-proxy: %s %s: %v", r.Method, r.URL.Path, err)
		http.Error(w, "codeg upstream unavailable", http.StatusBadGateway)
	}
	var handler http.Handler = proxy
	if strings.TrimSpace(*auth) != "" {
		user, pass, ok := strings.Cut(*auth, ":")
		if !ok || user == "" || pass == "" {
			fmt.Fprintln(os.Stderr, "ui-proxy: -auth 必须是 user:pass")
			os.Exit(2)
		}
		handler = basicAuth(proxy, user, pass)
	}
	log.Printf("ui-proxy listen=%s target=%s patch=%v auth=%v", *listen, *target, *patch, *auth != "")
	if err := http.ListenAndServe(*listen, handler); err != nil {
		log.Fatalf("ui-proxy: %v", err)
	}
}

func basicAuth(next http.Handler, user, pass string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="codeg"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

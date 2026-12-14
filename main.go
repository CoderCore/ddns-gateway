package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	configPath := flag.String("config", "", "INI 配置文件路径(默认: 可执行文件同目录,其次当前目录的 "+defaultConfigFile+")")
	flag.Parse()

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatalf("配置错误: %v", err)
	}
	dns, err := newAliDNS(cfg.AK, cfg.SK, cfg.DNSEndpoint)
	if err != nil {
		log.Fatalf("初始化阿里云客户端失败: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIP)
	mux.HandleFunc("/ddns", handleDDNS(cfg, dns))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "ok")
	})

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// Graceful shutdown so an in-flight alidns call isn't cut in half.
	idle := make(chan struct{})
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		log.Print("收到退出信号,正在关闭")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		close(idle)
	}()

	log.Printf("ddns-gateway 监听 %s", cfg.Listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-idle
}

// clientIP resolves the caller's IP. When the server sits behind a reverse
// proxy (Caddy/nginx), the proxy sets X-Forwarded-For; otherwise fall back
// to the direct connection address — the equivalent of PHP's REMOTE_ADDR.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if ip := strings.TrimSpace(strings.Split(xff, ",")[0]); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// handleIP is the /cip.php replacement: plain-text public IP echo, also
// doubles as a liveness probe.
func handleIP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintln(w, clientIP(r))
}

// handleDDNS is the /ddns.php replacement.
//
//	GET /ddns?domain=ddns.example.com&record=A&rr=@&value=1.2.3.4&token=xxx
//
// Parameter names are identical to the PHP version so existing cron scripts
// only need a URL swap. If value is empty, the caller's IP is used
// automatically (only valid for A/AAAA) — the intent of the original PHP's
// half-finished $newIp logic.
//
// The call is idempotent: when the record already points at the requested
// value nothing is written to alidns and the handler answers 200 with
// "changed": false. A router polling every N minutes therefore never
// triggers a pointless write (and never hits the timeout that surfaced as
// 504 upstream).
func handleDDNS(cfg Config, dns *AliDNS) http.HandlerFunc {
	allowedTypes := map[string]bool{"A": true, "AAAA": true, "CNAME": true, "TXT": true}

	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		// Shared token, constant-time compare.
		if subtle.ConstantTimeCompare([]byte(q.Get("token")), []byte(cfg.Token)) != 1 {
			fail(w, http.StatusUnauthorized, "token 无效")
			return
		}

		domain := strings.TrimSpace(q.Get("domain"))
		rtype := strings.ToUpper(strings.TrimSpace(q.Get("record")))
		rr := strings.TrimSpace(q.Get("rr"))
		value := strings.TrimSpace(q.Get("value"))

		switch {
		case domain == "":
			fail(w, http.StatusBadRequest, "DomainName Not Found!")
			return
		case rtype == "":
			fail(w, http.StatusBadRequest, "RecordType Not Found!")
			return
		case rr == "":
			fail(w, http.StatusBadRequest, "RR Not Found!")
			return
		case !allowedTypes[rtype]:
			fail(w, http.StatusBadRequest, "record 仅支持 A/AAAA/CNAME/TXT")
			return
		}

		if value == "" {
			if rtype != "A" && rtype != "AAAA" {
				fail(w, http.StatusBadRequest, "value 留空(自动取客户端 IP)仅支持 A/AAAA")
				return
			}
			value = clientIP(r)
			log.Printf("value 为空,自动使用客户端 IP %s", value)
		}

		res, err := dns.Update(domain, rr, rtype, value)
		if err != nil {
			log.Printf("ddns 更新失败: %v", err)
			fail(w, http.StatusBadGateway, err.Error())
			return
		}

		if res.Changed {
			log.Printf("ddns 已更新: %s %s %s: %s -> %s", res.Domain, res.RR, res.Type, res.OldValue, res.Value)
		} else {
			log.Printf("ddns 无变化: %s %s %s 已是 %s,未调用更新接口", res.Domain, res.RR, res.Type, res.Value)
		}

		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-DDNS-Changed", boolFlag(res.Changed))
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"changed":  res.Changed,
			"recordId": res.RecordID,
			"domain":   res.Domain,
			"rr":       res.RR,
			"type":     res.Type,
			"value":    res.Value,
			"oldValue": res.OldValue,
			"message":  changeMessage(res.Changed),
		})
	}
}

func boolFlag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func changeMessage(changed bool) string {
	if changed {
		return "IP 已变化,记录已更新"
	}
	return "IP 无变化,记录未改动"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "error": msg})
}

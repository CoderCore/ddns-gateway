package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadConfigINI checks the INI keys are read as documented and that a
// missing required key is reported instead of silently starting up broken.
func TestLoadConfigINI(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ddns-gateway.ini")
	body := `
; 注释行
[server]
listen = 127.0.0.1:9999

[aliyun]
access_key_id     = AKID
access_key_secret = SECRET
endpoint          = alidns.example.com

[auth]
token = TOKEN
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Listen != "127.0.0.1:9999" || cfg.AK != "AKID" || cfg.SK != "SECRET" ||
		cfg.Token != "TOKEN" || cfg.DNSEndpoint != "alidns.example.com" {
		t.Fatalf("配置读错: %+v", cfg)
	}

	// 缺 auth.token 必须报错
	badPath := filepath.Join(dir, "bad.ini")
	if err := os.WriteFile(badPath, []byte("[aliyun]\naccess_key_id = a\naccess_key_secret = b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(badPath); err == nil {
		t.Fatal("缺少 auth.token 时应返回错误")
	}
}

// TestLoadConfigDefaults verifies fallbacks when optional keys are omitted.
func TestLoadConfigDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ddns-gateway.ini")
	body := "[aliyun]\naccess_key_id = a\naccess_key_secret = b\n[auth]\ntoken = t\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Listen != ":8080" || cfg.DNSEndpoint != "alidns.aliyuncs.com" {
		t.Fatalf("默认值不对: %+v", cfg)
	}
}

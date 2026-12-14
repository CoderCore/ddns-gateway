package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/ini.v1"
)

// defaultConfigFile is looked up next to the executable first, then in the
// current working directory, so the binary can be dropped anywhere
// (e.g. /usr/local/bin) with its .ini beside it. -config overrides both.
const defaultConfigFile = "ddns-gateway.ini"

// Config holds all runtime settings. Values come from an INI file only —
// environment variables are deliberately ignored so that a single file is
// the one source of truth (easier to diff, chmod 600 and back up).
type Config struct {
	// Listen address of the HTTP server, e.g. ":8080" or "127.0.0.1:8080".
	Listen string
	// Alibaba Cloud credentials for the alidns API.
	AK string
	SK string
	// Shared token required on /ddns requests.
	Token string
	// alidns OpenAPI endpoint, defaults to the public one.
	DNSEndpoint string
}

// loadConfig reads the INI file at explicit (when non-empty) or the default
// location, and returns the resolved settings.
//
//	[server]
//	listen = 127.0.0.1:8080
//
//	[aliyun]
//	access_key_id     = LTAIxxxx
//	access_key_secret = xxxx
//	endpoint          = alidns.aliyuncs.com
//
//	[auth]
//	token = xxxx
func loadConfig(explicit string) (Config, error) {
	c := Config{
		Listen:      ":8080",
		DNSEndpoint: "alidns.aliyuncs.com",
	}

	path, err := resolveConfigPath(explicit)
	if err != nil {
		return c, err
	}

	f, err := ini.Load(path)
	if err != nil {
		return c, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
	}

	if k := f.Section("server").Key("listen"); k.String() != "" {
		c.Listen = strings.TrimSpace(k.String())
	}
	aliyun := f.Section("aliyun")
	c.AK = strings.TrimSpace(aliyun.Key("access_key_id").String())
	c.SK = strings.TrimSpace(aliyun.Key("access_key_secret").String())
	if v := strings.TrimSpace(aliyun.Key("endpoint").String()); v != "" {
		c.DNSEndpoint = v
	}
	c.Token = strings.TrimSpace(f.Section("auth").Key("token").String())

	var missing []string
	if c.AK == "" {
		missing = append(missing, "aliyun.access_key_id")
	}
	if c.SK == "" {
		missing = append(missing, "aliyun.access_key_secret")
	}
	if c.Token == "" {
		missing = append(missing, "auth.token")
	}
	if len(missing) > 0 {
		return c, fmt.Errorf("配置文件 %s 缺少必填项: %v(参考 deploy/ddns-gateway.ini.example)", path, missing)
	}

	log.Printf("已加载配置文件 %s", path)
	return c, nil
}

// resolveConfigPath returns the config file to use. Order:
//  1. explicit path from -config (must exist);
//  2. <dir of executable>/ddns-gateway.ini;
//  3. ./ddns-gateway.ini.
func resolveConfigPath(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return "", fmt.Errorf("指定的配置文件 %s 不可用: %w", explicit, err)
		}
		return explicit, nil
	}

	var candidates []string
	if exe, err := os.Executable(); err == nil {
		// /usr/local/bin/ddns-gateway may be a symlink; resolve it so the
		// config is looked up next to the real file.
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), defaultConfigFile))
	}
	candidates = append(candidates, defaultConfigFile)

	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	tried := candidates
	return "", fmt.Errorf("找不到配置文件 %s(已查找: %v),用 -config 指定路径", defaultConfigFile, tried)
}

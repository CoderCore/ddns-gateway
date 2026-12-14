# ddns-gateway

PHP `cip.php` + `ddns.php` 的 Go 重写版:**一个二进制,同时提供 IP 回显和阿里云 DDNS**。

## 接口(参数与原 ddns.php 完全兼容)

| 路径 | 说明 |
|---|---|
| `GET /` | 纯文本回显客户端公网 IP(原 `cip.php`) |
| `GET /ddns?domain=&record=&rr=&value=&token=` | 更新阿里云 DNS 记录(原 `ddns.php`) |
| `GET /healthz` | 健康检查 |

`/ddns` 行为细节:

- `record` 只接受 `A` / `AAAA` / `CNAME` / `TXT`(大小写不敏感);
- `value` 留空且类型为 A/AAAA 时,**自动取调用方 IP**(反代场景下读 `X-Forwarded-For` 第一段,等价原 PHP 里没写完的 `$newIp` 逻辑);
- **幂等**:先用 `DescribeSubDomainRecords`(按 FQDN 精确查询,一次请求恒定返回该主机记录,不受域名记录总数影响)读出当前值,与目标值一致时**不调用** `UpdateDomainRecord`,直接 HTTP 200 返回 `"changed": false`。路由器固定间隔轮询、IP 没变时既不打阿里云写接口,也不会再出现上游超时/504(响应头 `X-DDNS-Changed: 0/1` 便于脚本判断);
- 查询用 `rr` 拼出 FQDN(`rr=chr` + `example.com` → `chr.example.com`,`rr=@` 用域名本身),并带 `Type` 过滤——同一主机记录可能同时有 A 和 AAAA(`chr` 就是),不带 Type 会一起返回、取错记录会把 IPv4 写进 AAAA;
- 同名同类型有多条时(多线路/权重),优先选 `Line=default` 且 `Status=ENABLE` 的那条;
- 比较规则:A/AAAA 按解析后的地址比(IPv6 大小写、压缩写法差异不算变化),CNAME 忽略大小写和末尾点,TXT 忽略包裹引号;
- 域名必须已在阿里云 DNS 托管,记录必须已存在(在控制台添加一次即可);
- alidns 客户端带超时(连接 5s / 读 15s),不会无限挂住连接;
- 响应统一 JSON:成功 `{"ok":true,"changed":false,"recordId":"...","domain":...,"value":...,"oldValue":...}`,失败 `{"ok":false,"error":"..."}` 并带对应 HTTP 状态码(401 无 token / 400 参数 / 502 阿里云 API 错误)。

## 配置(INI,不读环境变量)

配置文件格式为 INI,**程序只从文件读取,不读任何环境变量**。查找顺序:

1. `-config <path>` 指定的路径;
2. 可执行文件同目录的 `ddns-gateway.ini`(软链接会先解析到真实文件);
3. 当前工作目录的 `ddns-gateway.ini`。

```ini
[server]
listen = 127.0.0.1:8080        ; 默认 :8080

[aliyun]
access_key_id     = LTAIxxxx   ; 必填
access_key_secret = xxxx       ; 必填
endpoint          = alidns.aliyuncs.com   ; 一般不用改

[auth]
token = xxxx                   ; 必填,/ddns 的共享 token
```

完整示例见 `deploy/ddns-gateway.ini.example`。`;` 和 `#` 都是注释;改了配置要重启进程。AK/SK 不进源码,配置文件务必 `chmod 600`。

## 构建

```bash
# 开发机(macOS):
go mod tidy && go build -o ddns-gateway .
go test ./...

# 交叉编译部署到 Linux 服务器(静态链接、已 strip,约 9MB):
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o ddns-gateway-linux .
```

## 部署(Linux + systemd + Caddy)

```bash
sudo install -D -m 755 ddns-gateway-linux /usr/local/bin/ddns-gateway
# 配置文件 = 可执行文件同目录的 ddns-gateway.ini
sudo install -D -m 600 deploy/ddns-gateway.ini.example /usr/local/bin/ddns-gateway.ini
sudo vi /usr/local/bin/ddns-gateway.ini     # 填入真实 AK/SK/token
sudo cp deploy/ddns-gateway.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now ddns-gateway
# 配置想放 /etc 下: ExecStart 加 -config /etc/ddns-gateway/ddns-gateway.ini
# Caddy: 参考 deploy/Caddyfile(自动 HTTPS)
```

## 迁移现有 cron

原 PHP 调用:

```
http://yourhost/ddns.php?domain=ddns.example.com&record=A&rr=@&value=1.2.3.4
```

新调用(value 不传,自动取调用方 IP;注意换成 HTTPS):

```bash
curl -fsS "https://ddns.example.com/ddns?domain=ddns.example.com&record=A&rr=@&token=<TOKEN>"
```

路由器/脚本里想只在 IP 变化时才当"成功更新"处理,看响应头即可:

```bash
changed=$(curl -fsS -D - -o /dev/null "https://ddns.example.com/ddns?...&token=..." | awk -F': ' 'tolower($1)=="x-ddns-changed"{print $2}' | tr -d '\r')
```

IP 查询:`curl -fsS https://ddns.example.com/`

## 安全说明

- 原 `ddns.php` 无任何鉴权,任何人都能改你的 DNS——新版 `/ddns` 必须带正确 token(常量时间比较);
- 建议 token 只通过 HTTPS 传输(Caddy 自动证书);
- 如需更严,可在防火墙层对 `/ddns` 加 IP 白名单,或服务端扩展。

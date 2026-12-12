# AGENTS.md

单一二进制 Go HTTP 服务：接收客户端脚本上报的 IPv6 地址，并调用阿里云 DNS 更新 AAAA 记录。模块名 `go_ddns`，Go 1.24。仓库文档/注释中英文混合。

## 代码结构

- `main.go` — 仅入口：打印版本号、加载配置、组装 Server、启动监听（`:8080`）
- `version.go` — 版本号常量 `version`（格式 `<语义版本>-<发布日期 YYYYMMDD>`），每次发布手动更新；启动时最先打印
- `config.go` — `Config`/`Account`/`Node` 结构、`loadConfig`/`saveConfig`（路径参数化；加载时解密凭据、保存时加密凭据）、`splitDomainEntry`（域名条目 → 阿里云 DomainName/RR 对）、`resolveAccount`（点号路径账号引用解析）
- `secret.go` — 凭据加解密：内置串 + 随机标记 SHA-256 派生 AES-256-GCM 密钥，密文格式 `enc:<标记>|<base64url(nonce‖密文)>`；`encryptSecret`/`decryptSecret`/`isEncryptedSecret`
- `cache.go` — `Record` 与带锁的 TTL 内存缓存（`Cache`），TTL/长度限制常量在此
- `server.go` — `Server` 结构体（封装配置/缓存/basePath/锁）+ 全部 HTTP handler；DNS 更新抽象为 `DNSUpdater` 接口，通过 `ManagerFactory` 注入（生产用 `aliyunManagerFactory`，测试用 fake）；`publicIPv4` 判断探测到的 IPv4 是否可登记（排除私网/环回/链路本地/未指定/组播/CGNAT 100.64.0.0/10）
- `aliddns/` — 阿里云 alidns SDK 封装，`*DNSManager` 直接满足 `DNSUpdater`；`checkSubDomain` 对根记录（RR=`@`）特判为按裸域名查询（`@.example.com` 不是合法查询）
- 单元测试均在 `package main`（`*_test.go`），不依赖网络

## 构建与验证

- 有单元测试、无 lint 配置、无 CI。验证：`go build ./...`、`go vet ./...`、`go test ./...`
- 部署构建（Linux 二进制）：`GOOS=linux GOARCH=amd64 go build -o go_ddns .`（注意是 `.` 不是 `main.go`，代码已拆分为多文件）
- 本机默认 GOPROXY（proxy.golang.org）连不上会超时；下载依赖时用 `$env:GOPROXY='https://goproxy.cn,direct'`

## Docker

- 多阶段构建：容器内编译，**无需**任何准备；镜像 tag 为版本号（README 的构建命令用 sed 从 `version.go` 自动提取，同时打 `latest`），导出文件名带版本号
- 配置**不再打包进镜像**（含 AccessKey）：运行时挂载 `-v ./config.toml:/app/config.toml`；不挂载时首次启动会在容器内生成默认空配置（容器删除后丢失）
- `.dockerignore` 已排除 `.git`/`.idea`/`config.toml`/旧二进制

## 配置文件的坑

- 配置路径硬编码为相对 CWD 的 `config.toml`，没有命令行参数。唯一的环境变量是 `BASE_PATH`，非空时覆盖配置中的 `base_path`（路由前缀）
- `base_path` 为空是合法的：会规范化为 `/`，服务可零配置启动（`normalizeBasePath` 统一处理；历史上空值曾导致注册路由时 panic，已修复并有回归测试）
- 服务端会在运行时**写回 `config.toml`**：首次 `POST /list` 提交密码时会初始化管理员密码（bcrypt 加密后存入配置）。因此该文件必须可写。写回时凭据字段一律加密（见下条"凭据加密"），明文不会落盘
- 存在两套互不相关的密码机制：
  - bcrypt 管理员密码，用于校验 `/list`（见上条）；**不参与凭据加密**，文件中保持 bcrypt 哈希原样
  - 每个 `[nodes.<host>]` 条目中的 `Password`，与 POST 的 `p` 字段做常数时间比较，用于授权 DNS 更新（文件里存密文，内存里是明文）
- **凭据加密**（不变量：文件里永远只有密文，内存里永远是明文）：
  - 凭据字段 = `Account.AccessKeyID`/`AccessKeySecret` + `Node.Password`；`loadConfig` 时 `enc:` 前缀值解密进内存，无前缀的非空明文**立即加密写回文件**（注释因此丢失）；`saveConfig` 时一律加密后 marshal（用副本，不改调用方的 Config）
  - 解密失败（密文损坏/内置串不匹配）→ `loadConfig` 返回错误，**启动失败**（main.go log.Fatalf），不会带病运行
  - 空值跳过（默认配置生成路径不受影响）；全部已是密文时加载不写回文件（避免每次启动都重写）
  - 安全模型：内置串在二进制里（逆向可提取），防的是"只拿到配置文件"的场景，不针对有意逆向者；不要改成 MD5 等哈希——SDK 签名需要密钥原文，必须可逆
  - ⚠️ `secretBuiltin`（secret.go）不可随手更换：更换后所有现存 `enc:` 密文解密失败，启动直接报错。轮换流程：旧二进制还原明文 → 改常量重建 → 启动自动重新加密
- `[nodes]` map 以节点 key（POST 的 `host` 字段）索引。不在 `[nodes]` 中的 host 永远不会触发 DNS 更新，且仅在缓存数 < `max_count` 时缓存
- 配置为新格式（**不兼容旧的冒号格式、内联凭据写法和旧的扁平 `[accounts.<name>]`/`[aliyun.<host>]`**）：
  - `[accounts.<provider>.<name>]` 定义凭据 + `RootDomain`（根域名，必填），按 DNS 服务商分层；目前只实现了 `aliyun`（`aliyunProvider` 常量），其他 provider 的引用记 error 日志、不缓存不更新（留扩展点）
  - `[nodes.<host>]` 用 `Account = "<provider>.<name>"` 引用（必填），点号路径按**第一个点号**拆分 provider 和账号名（`resolveAccount`）
  - 域名分两个列表：`DomainsV6` → 每个条目更新 AAAA（值 = 上报的 IPv6）；`DomainsV4` → 每个条目更新 A（值 = 服务端探测的客户端 IPv4，`getClientIP`：XFF→X-Real-IP→RemoteAddr）。旧的单一 `Domains` 字段已移除，配置里再出现 `Domains` 键会**启动报错**（`loadConfig` 用 `toml.Decode` 检查未识别 key，避免静默不更新）
  - 域名条目写**完整域名**（`splitDomainEntry` 解析）：`www.example.com` → RR=`www`；`a.b.example.com` → RR=`a.b`（多级）；等于 `RootDomain` 本身 → RR=`@`（根记录）；大小写不敏感
  - 域名条目不属于 `RootDomain`：记 error 日志跳过，**host 照常缓存**（与 DNS 调用失败语义一致）
  - `DomainsV4` 存在但探测到的 IPv4 不是可用公网地址（`publicIPv4` 为 false：私网/环回/链路本地/未指定/组播/CGNAT/IPv6/空）：记日志跳过 A 更新，**host 照常缓存、AAAA 照常**；后续上报拿到可用 IPv4 会重新触发
  - `Account` 缺失或引用了 `[accounts]` 中不存在的账号：记 error 日志，**不缓存、不更新**（故意的：缓存后"无变化"短路会永远阻断后续触发，修好配置后下次上报仍能重新触发）
- 配置示例见 `config.sample.toml`（带中文注释）

## HTTP 行为（不要"修复"这些）

- 路由挂在 `basePath` 下：`GET /` → 返回客户端 IP；`GET /list` → 密码表单；`POST /list` → 缓存记录（24 小时过期，按时间倒序，UTC+8 显示）；`POST /` → 上报
- `POST /` 同时接受 JSON（`Content-Type: application/json`，字段 `host`/`ipv6`/`p`）和表单数据。校验（`host` ≤16 字符、`ipv6` ≤39）和变更检测**静默失败，返回 HTTP 200 空 body** —— 这是有意设计
- 客户端 IPv4 依次从 `X-Forwarded-For` → `X-Real-IP` → `RemoteAddr` 获取（适配反向代理）
- DNS 更新在 goroutine 中异步执行（`go s.updateAliyunDNS(...)`），失败只记日志，不影响上报响应

## 客户端脚本

`reportv6.sh` / `reportv6.cmd` 是客户端示例脚本，URL/host/密码均为占位符。注意：
- 两者通过 `DEBUG` 开关控制 dry-run：`1`=只打印命令不执行，`0`=实际执行 curl（默认）；调试时还会打印探测到的 IPv6
- `reportv6.cmd` 通过 grep `netsh` 输出中的中文标签 `临时`（临时地址）来提取 IPv6，因此仅适用于中文 locale 的 Windows，且文件必须保持 UTF-8 编码
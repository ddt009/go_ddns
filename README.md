# go_ddns

自用的 go 语言编写的 aliyun 记录 ipv6 服务端

## 功能说明

1. get / 时显示来访 IP
2. get /list 时显示密码提交 html 内容
3. post /list 时检查密码，密码正确列出缓存的有效值，按 at 时间戳从大往小排序，其中 at 的时间戳以东 8 区格式化显示；密码错误则显示来访 IP
4. post / 时为提交数据参数有 host 和 ipv6,保存的对象为数组，内容为 host,ipv6,ipv4 来访 IP,at 当前时间戳
5. 初始化密码，检查密码时如果缓存里没有保存的密码，就将当前要校验的密码作为密码保存，同时进入密码验证正确的流程,密码保存在配置文件中
6. 密码保存和校验密码使用相同的算法 bcrypt
7. 缓存类以 go 读写内存来实现，内容 24 小时后过期
8. 只接受 utf-8 编码，参数 host 长度不超过 16,ipv6 不超过 39
9. 缓存以 host 为键名，存入前检查 ip4 和 ip6 内容和缓存的是否不同，有变化才存入，如果变化的是 ipv6，调用阿里云修改域名解析
10. 修改解析前从配置文件读取相应 host 的配置，没有则不更新
11. 配置文件使用 toml，支持多个账号和多个域名：账号凭据在 `[accounts.<provider>.<name>]` 表中定义（目前 provider 为 `aliyun`，含 `RootDomain` 根域名），`[nodes.<host>]` 条目通过 `Account = "<provider>.<name>"`（如 `"aliyun.main"`）引用账号；`DomainsV6` 列出的域名更新 AAAA 记录（值 = 上报的 IPv6），`DomainsV4` 列出的域名更新 A 记录（值 = 服务端探测的客户端 IPv4，私网/环回等不可用地址自动跳过），域名写完整域名（如 `www.example.com`，与根域名相同表示根记录），详见 config.sample.toml
12. 凭据（AccessKeyID/AccessKeySecret/Password）支持加密存储：配置中直接写明文即可，服务启动加载时自动加密为 `enc:<随机标记>|<密文>` 格式写回配置文件，运行时解密到内存使用；文件里不再出现明文凭据。加密使用程序内置密钥派生的 AES-256-GCM，只拿到配置文件（没有二进制）无法解密；密文损坏或二进制不匹配时启动失败并报错。管理员密码仍为 bcrypt 单向哈希，不参与加密

## 编译为 linux64 位名为 go_ddns

```
GOOS=linux GOARCH=amd64 go build -o go_ddns .
```

本地开发验证：`go build ./...`、`go vet ./...`、`go test ./...`

版本号在 `version.go` 中维护（格式 `<语义版本>-<发布日期 YYYYMMDD>`），每次发布前手动更新；程序启动时会在日志最前面打印版本号（配置加载失败时也能看到）。

## Dockerfile

镜像为多阶段构建：编译在容器内完成，无需预先编译二进制或准备 config.toml。
配置含 AccessKey 等敏感信息，不再打包进镜像，建议运行时挂载（见下方映射用法示例）；不挂载时首次启动会在容器内自动生成默认空配置（容器删除后丢失）。

### 生成并导出镜象

镜像 tag 使用版本号（自动从 `version.go` 提取，无需手动维护），同时打 `latest` 标签便于运行引用；导出文件名也带版本号，避免不同版本互相覆盖：

```
TAG=$(sed -n 's/^const version = "\(.*\)"/\1/p' version.go)
sudo docker build . --tag go-ddns:$TAG --tag go-ddns:latest
sudo docker save go-ddns:$TAG go-ddns:latest >./go-ddns-$TAG.img
sudo zip ./go-ddns-$TAG.img.zip ./go-ddns-$TAG.img
sudo rm ./go-ddns-$TAG.img
```

### 导入镜像

```
# 目录下只保留要导入的那一个 go-ddns-*.img.zip
unzip go-ddns-*.img.zip
sudo docker load < go-ddns-*.img
rm go-ddns-*.img*
```

### 运行镜象

```
docker run --restart=always --name go-ddns -p 8080:8080 --log-opt max-size=1m -d go-ddns
# 映射用法示例
docker run --restart=always --name go-ddns -p 8080:8080 -v ./config.toml:/app/config.toml --log-opt max-size=1m -d go-ddns
```

默认使用 `latest` 标签；如需固定某个版本，把命令末尾的 `go-ddns` 换成 `go-ddns:<版本号>`（`docker images go-ddns` 查看现有标签）。

## windows 上报代码参考reportv6.cmd

1.  Windows11 下 计算机管理->系统工具->任务计划程序->创建任务(不是基本任务)
2.  常规选项卡：填写名称(随意)/勾选不管用户是否登录都要运行/更改用户为 system
3.  触发器：新建触发器->开始任务：启动时/延迟任务时间 30 秒/重复间隔 1 小时，持续时间无限期/已启用
4.  操作：新建->启动程序/程序或脚本(浏览到脚本文件)
5.  设置：去除勾选"如果任务超过以下时间，停止任务"

## linux ## windows 上报代码参考reportv6.sh

```
# 在 crontab 里添加开机一次和每5分钟执行
@reboot  sleep 60 && /bin/sh /root/reportipv6.sh
*/5 * * * * /bin/sh /root/reportipv6.sh
# 
```

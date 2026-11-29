# Telegram 下载管理器

独立重构的管理后台，用一个 Telegram 用户会话下载已获准访问的消息附件。支持原消息链接、按范围下载历史消息、持久化队列和按实际目录浏览文件。默认监听 `127.0.0.1:10007`。

## 从旧项目取用的功能

| 功能 | 旧项目 | 新项目 |
|---|---|---|
| 从链接下载 | 解析 Telegram 消息链接，以当前账号解析会话并获取附件，然后加入下载队列。 | 支持公开消息、已可访问的私有频道消息及带论坛主题的消息链接。每行一个链接，可选一个或多个保存目录。 |
| 下载历史消息 | 按聊天读取更早或较新的历史消息，支持条数、日期及起始消息 ID，持久化游标并分批加入队列。 | 使用「下载历史消息」入口。按目标组合保存进度，批次与游标一起入库，重启后继续。只把可以下载的附件加入队列。 |
| 队列 | 暂停、取消和清除已完成队列记录独立于媒体文件删除。 | 队列直接读取 SQLite。取消或删除任务保留已完成文件，未完成的临时文件会清理。部分目标完成时，重试跳过成功目标。 |
| 文件管理 | 管理员可查看配置的下载目录，清除文件要显式操作。 | 按实际文件夹浏览每个保存目标，包括手动放入的文件。支持图片缩略图、选择、独立批量下载和确认后删除原文件。 |
| 保存路径 | 默认本地，也可用内置 SMB 客户端保存。 | 同一任务可选多个本地、SMB、WebDAV 目录。本地和 SMB 直写到目标临时文件。WebDAV 在本机暂存完成，再经 WebDAV 上传并发布，成功或失败都会清理本机暂存。 |

旧项目的实时监控、转发、救援模式、访客、内容审核、AI、集群、备份和同步没有接入。队列删除、文件管理删除和 Telegram 源消息删除是独立操作。

### 旧项目的救援模式

旧版把符合配置的下载标记为临时保留，默认期限为 48 小时。如果在期限内收到 Telegram 的源消息删除通知，已保存或已成功在途保存的文件会转为长期保留。超过期限且未标记为已救援或固定的文件，会由后台清理。Telegram 已经删除、服务器尚未取得内容的文件无法通过这个模式恢复。该模式依赖源消息删除事件，这一版只分析其行为。

### Telegram 接口

使用自己的 API ID 和 API Hash，通过 Telegram 公开的 MTProto 用户接口登录、读历史和下载。使用一个工作线程和单路媒体连接，收到 `FLOOD_WAIT` 会记录等待时间，过期后再继续。跳过 Telegram 标记为禁止转发、阅后即焚或自毁的内容。不加入频道、不标记已读、不下载外部链接，也不绕过访问限制。Telegram 仍会根据其规则判断账号使用行为。

- [获取 Telegram API ID](https://core.telegram.org/api/obtaining_api_id)
- [Telegram API 使用条款](https://core.telegram.org/api/terms)
- [历史消息接口](https://core.telegram.org/method/messages.getHistory)
- [Telegram 文件与错误处理](https://core.telegram.org/api/files)

## 配置

将 [config.example.json](config.example.json) 保存为 `config.json`，替换管理密码。Linux 权限用 `chmod 600 config.json`，只给服务运行用户读。管理密码直接从 `webPassword` 读取，Telegram 网页登录会话保存在 `stateDir`。相对目录以配置文件所在目录为基准。

| 设置 | 含义 |
|---|---|
| `listen` | 默认 `127.0.0.1:10007`。在 HTTPS 反代后运行时建议仍监听回环，设 `secureCookies: true` 并保留原始 Host。 |
| `telegram` | 可预填 `apiID` 和 `apiHash`，也可启动后进入「设置 → Telegram API」填写，然后在「Telegram 账号」登录。 |
| `destinations` | 在配置文件初始化，也可在「设置 → 保存目录」添加、编辑或选择本机已有目录。添加任务时可勾选多个。已入队后请保持目标 ID 和路径一致。 |
| `localRoots` | 网页允许选择的本地根目录。留空时使用配置文件中的本地下载目录。 |
| `allowedClients` | 可选的客户端 CIDR 网段。配置后只允许这些网段访问后台。 |
| `updates` | `mode` 支持 `manual`、`check`、`install`。后两种每 24 小时检查一次。 |

保存目录示例

```json
[
  { "id": "local", "name": "本地", "type": "local", "path": "/srv/telegram-downloads" },
  { "id": "nas", "name": "NAS", "type": "smb", "path": "//nas/media/telegram", "username": "your-user", "password": "your-password" },
  { "id": "dav", "name": "WebDAV", "type": "webdav", "path": "https://dav.example.net/files/telegram/", "username": "your-user", "password": "your-password" }
]
```

SMB 使用原生签名连接，目标共享及子目录应已存在。WebDAV 需要目标已有目录和 `PROPFIND`、`PUT`、`MOVE` 权限，默认要求 HTTPS，不跟随重定向。只有明确配置该目标的 `allowPlainHTTP: true` 才使用 HTTP。WebDAV 上传从 `stateDir/staging` 读取临时文件，源文件下载成功后才开始上传。

网页保存的 API、目录和更新策略存放在权限为 0600 的 `stateDir/web-settings.json`。保存后会重新加载服务并恢复待处理任务。管理密码、监听地址、客户端网段和更新信任公钥由主配置文件维护。界面语言支持简体中文和 English，可在设置中切换。

## 启动

### 命令行

在项目目录使用 Go 1.27 或更新的补丁版本构建。

```sh
go build -trimpath -o tdm .
chmod 600 config.json
./tdm serve --config config.json
```

### systemctl

以下以专用系统用户 `tdm` 为例。使用单独的配置文件，将 `stateDir` 设为 `/var/lib/tdm`，本地目标用 `/srv/telegram-downloads`。

```sh
sudo useradd --system --home-dir /var/lib/tdm --shell /usr/sbin/nologin tdm
sudo install -m 0755 tdm /usr/local/bin/tdm
sudo install -d -o root -g tdm -m 0750 /etc/tdm
sudo install -o tdm -g tdm -m 0600 config.json /etc/tdm/config.json
sudo install -d -o tdm -g tdm -m 0750 /srv/telegram-downloads
sudo install -m 0644 deploy/telegram-download-manager.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now telegram-download-manager
sudo systemctl status telegram-download-manager
```

如需其他本地目标，给服务用户该目录权限，并在服务配置的 `ReadWritePaths` 中加入目标目录。查看日志用 `journalctl -u telegram-download-manager`。配置改动后用 `sudo systemctl restart telegram-download-manager` 重新加载。

## GitHub 更新

配置 `updates.repository` 为 `owner/repo`，在「设置 → 软件更新」手动检查，也可选每日检查。私有仓库还需在主配置加入 `updates.githubToken`，建议只授权该仓库的 Contents 读取。自动安装在 Linux 上使用 `install`，另外需要 `updates.publicKey`。公钥是 Ed25519 原始 32 字节的 Base64，私钥留在发布者手里。

发布标签采用 `vMAJOR.MINOR.PATCH`。每个平台发布三份 Release 附件，如 `tdm-linux-amd64`、`tdm-linux-amd64.json` 和 `tdm-linux-amd64.sig`。清单包含 `Version`、`OS`、`Arch`、`SHA256`、`Size`，签名是对清单原始字节执行 Ed25519 签名，再以 Base64 写入 .sig。构建时用 `go build -ldflags="-X main.version=v0.1.0" -o tdm-linux-amd64 .` 注入与标签一致的版本。

更新代码只接受已签名且哈希、版本和架构匹配的二进制。更新程序会在状态目录中保存新版，安排进程重新启动。新版不能完成启动时会继续使用上一个版本。

## 预览

预览可用独立配置运行 `tdm serve --config preview.json --demo`。演示仅允许回环监听，使用本地生成的示例文件、聊天和队列，不填写 Telegram API 或 GitHub 仓库。

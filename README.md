# Telegram 下载管理器

**简体中文** · [English](README.en.md)

通过 Web 后台登录 Telegram 并下载当前账号有权访问的消息附件。服务默认监听 `0.0.0.0:10007`，后台支持简体中文和 English。

## 功能介绍

| 功能 | 说明 |
|---|---|
| 从链接下载 | 支持公开消息、当前账号可访问的私有消息及论坛主题中的消息。每行一个链接，可勾选多个下载目录。浏览器会记住上次提交的选择。 |
| 下载历史消息 | 从会话列表选择聊天，按消息条数、日期或起始消息 ID 下载附件。保存历史读取进度，重启后可继续。 |
| 自动下载会话 | 在「Telegram 账号」中选择会话，或用公开用户名或链接添加账号可访问的会话。可多选下载目录及图片、视频、音频、其他文件类型。下载目录或下载类型留空时停止自动下载，重新启用后从新消息开始。可选在所有目标保存成功后删除该条 Telegram 原消息，默认关闭。 |
| 下载队列 | 显示单任务下载速度、总下载速度和预计剩余时间。可暂停、重试和删除任务。同一任务写入多个目录时，重试会跳过已完成的目标。失败或取消时清理未完成的临时文件。 |
| 下载目录 | 支持本地、SMB 和 WebDAV。本地和 SMB 可按目录选择先暂存。WebDAV 在本机暂存完整文件，再上传到目标目录。 |
| 文件管理 | 浏览各目标的实际目录，包括手动放入的文件。支持图片缩略图、多选、批量下载和确认后删除原文件。 |

下载完成的文件永久保留。Telegram 原消息被删除或队列记录被清除时，已保存的文件仍可使用。需要删除文件时，可以在文件管理中操作。

### Telegram 接口

使用自己的 API ID 和 API Hash，通过 Telegram 公开的 MTProto 用户接口登录、读历史和下载。默认最多同时下载 5 个文件。每个账号在同一数据中心的任务共用一条普通连接，并可为单个文件另用一条媒体专用连接。链接下载和自动下载都支持多账号协作，每个参与账号最多使用两条连接。专用连接不可用时，通过普通连接继续下载。Telegram 也会限制同一数据中心的文件并发。收到 `FLOOD_WAIT` 会记录等待时间，过期后再继续。跳过 Telegram 标记为禁止转发、阅后即焚或自毁的内容。不加入频道、不标记已读、不下载外部链接，也不绕过访问限制。Telegram 仍会根据其规则判断账号使用行为。

- [获取 Telegram API ID](https://core.telegram.org/api/obtaining_api_id)
- [Telegram API 使用条款](https://core.telegram.org/api/terms)
- [历史消息接口](https://core.telegram.org/method/messages.getHistory)
- [Telegram 文件与错误处理](https://core.telegram.org/api/files)

## 安装

### 一键安装

```sh
(
  installer=$(mktemp) || exit 1
  trap 'rm -f -- "$installer"' EXIT
  curl -fsSL https://raw.githubusercontent.com/josemims31/telegram-download-manager/main/install.sh -o "$installer" &&
  sudo bash "$installer"
)
```

适用于 Linux x86-64 和 ARM64，需要 systemd、curl、OpenSSL 3 和 Python 3。脚本验证签名安装包，将项目安装到 `/opt/telegram-download-manager`，然后启动服务并设置开机自启。首次安装会显示自动生成的后台密码。已下载源码时，可在项目根目录直接执行 `sudo bash install.sh`。

安装后打开 `http://<服务器IP>:10007/`。

## 启动

### systemd 服务管理

服务名称为 `tdm.service`。安装完成后，服务会自动启动并设为开机自启。

```sh
# 查看服务状态
sudo systemctl status tdm

# 启动、停止、重启服务
sudo systemctl start tdm
sudo systemctl stop tdm
sudo systemctl restart tdm

# 启用、取消开机自启
sudo systemctl enable tdm
sudo systemctl disable tdm

# 查看是否已启用开机自启
systemctl is-enabled tdm

# 立即启动并设为开机自启
sudo systemctl enable --now tdm

# 查看服务日志
sudo journalctl -u tdm
```

### 前台运行

一键安装已提供可执行文件。如需在终端前台运行，先停止 systemd 服务，再用服务账号启动。

```sh
sudo systemctl stop tdm
cd /opt/telegram-download-manager
sudo -u telegram-download-manager ./tdm serve
```

### 配置

全新安装会从 [配置模板](config/config.example.json) 创建 `config/config.json`，仅随机生成 `webPassword`。常规升级保留已有配置。Telegram 登录会话保存在 `stateDir`。相对路径以 `config/` 为基准，配置文件权限为 0600。

| 设置 | 含义 |
|---|---|
| `listen` | 默认 `0.0.0.0:10007`，可修改监听地址和端口。在 HTTPS 反代后运行时，可设为 `127.0.0.1:10007`，并启用 `secureCookies: true`、保留原始 Host。 |
| `telegram` | `apiID` 可写为 `"12345678"` 或 `12345678`，`apiHash` 使用字符串。也可启动后进入「设置 → Telegram API」填写，然后在「Telegram 账号」登录。 |
| `destinations` | 在配置文件初始化，也可在「设置 → 下载目录」添加、编辑或选择本机已有目录。添加任务时可勾选多个。已入队后请保持目标 ID 和路径一致。 |
| `concurrentDownloads` | 同时下载文件数上限，支持 1 至 5，默认 5，可在「设置 → 下载」修改。 |
| `allowedClients` | 可选的客户端 CIDR 网段。配置后只允许这些网段访问后台。 |
| `trustedProxies` | 允许发送 `X-Forwarded-For` 和 `X-Forwarded-Proto` 的代理来源。全新安装信任 `127.0.0.1/32`、`10.0.0.0/8`、`172.16.0.0/12` 和 `192.168.0.0/16`。 |

下载目录示例

```json
[
  { "id": "local", "name": "本地", "type": "local", "path": "../data/downloads" },
  { "id": "nas", "name": "NAS", "type": "smb", "path": "//nas/media/telegram", "username": "your-user", "password": "your-password" },
  { "id": "dav", "name": "WebDAV", "type": "webdav", "path": "https://dav.example.net/files/telegram/", "username": "your-user", "password": "your-password" }
]
```

SMB 使用原生签名连接，目标共享及子目录应已存在。WebDAV 需要目标已有目录和 `PROPFIND`、`PUT`、`MOVE` 权限，默认要求 HTTPS，不跟随重定向。只有明确配置该目标的 `allowPlainHTTP: true` 才使用 HTTP。WebDAV 会在下载完成后上传。

网页保存的 Telegram API、下载目录和下载设置存放在权限为 0600 的 `stateDir/web-settings.json`。保存后会重新加载设置并恢复待处理任务。管理密码、监听地址和客户端网段在主配置文件中修改。界面语言支持简体中文和 English，可在设置中切换。

需要调整监听地址、端口或密码时，编辑 `/opt/telegram-download-manager/config/config.json` 后执行 `sudo systemctl restart tdm`。

| 目录或文件 | 用途 |
|---|---|
| `src/` | GitHub 仓库中的应用源码及 Web 静态文件 |
| `config/` | 配置模板及本机配置 |
| `data/state/` | 数据库、Telegram 会话和后台设置 |
| `tmp/` | 等待写入目标的下载暂存文件 |
| `data/downloads/` | 默认的本地下载目录 |
| `/etc/systemd/system/tdm.service` | 系统服务及开机启动入口 |

在「设置 → 下载目录 → 编辑」中手动输入最终保存路径，可以为本地目录和 SMB 单独开启「使用本地硬盘缓存」。系统已挂载的 NFS 可以作为本地目录使用。请先挂载再在后台添加。若直接编辑配置文件，可在该目录设 `requireNetworkMount: true`，挂载不可用时任务会报错。WebDAV 始终使用缓存。配置文件可为目录设置 `stageBeforeSaving: true`。缓存固定使用安装目录的 `tmp/`，与 `data/`、`config/` 同级。文件写入所有目标后清理缓存。同名文件自动编号。目标写入失败时可以重试，程序会复用已完整下载的缓存文件。

新增本地下载目录或修改路径时，输入服务器上已存在的绝对路径。后台会以服务账号测试写入，失败时会提示权限原因及相应的授权命令或 systemd 配置。

服务以专用系统用户运行。需要写入其他本地目录时，给服务用户相应权限，再通过 `systemctl edit tdm` 为该目录添加 `ReadWritePaths`。

### 预览

预览可用独立配置运行 `tdm serve --config preview.json --demo`。演示仅允许回环监听，使用本地生成的示例文件、聊天和队列。请在演示配置中将 `telegram.apiID` 设为 `0`。

## 更新

在服务器终端重新执行[一键安装命令](#一键安装)即可更新。脚本每次运行都会查询 GitHub 的最新正式版，下载并验证对应架构的签名安装包，然后替换程序并重启 `tdm`。现有配置、Telegram 登录会话和下载文件会保留。

更新后可运行 `/opt/telegram-download-manager/tdm version` 查看当前版本。

## 卸载

```sh
sudo bash /opt/telegram-download-manager/install.sh uninstall
```

卸载会停止服务、取消开机自启，并删除服务文件和整个安装目录。目录内的配置、账号会话、数据库和本地下载文件都会删除。自行指定的外部下载目录独立保留。

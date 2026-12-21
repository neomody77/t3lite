# t3lite 离线分发

本目录的 `dist.py` 用 Python 3.11+ 标准库打包和安装。每个平台生成一个独立 ZIP，内含安装程序、正式 Go 服务、Web 和 RTC 静态文件。目标机需要 Python 和 POSIX shell，启动时无需 Go、Node 或源码。以下示例使用已离线准备好 Python 的 uv。请从本目录运行，使用绝对路径且路径中不含软链接，macOS 的临时路径可用 `pwd -P` 转成物理路径。

## 构建

准备好 Go 1.27.4、上游脚本需要的本地模块缓存和已编译的 `apps/web/dist`。使用无部署配置的干净 Web 构建，清空构建环境和仓库 env 文件中的站点、Relay、登录和其他私有参数。Web 构建时注入的任意字符串无法靠文件名或模式扫描完全识别。只接受可信构建输入。

```sh
set -eu
work=$(mktemp -d)
work=$(cd "$work" && pwd -P)
export TMPDIR="$work"
web=$(cd ../../../web/dist && pwd -P)
uv run --offline --no-project python -I ../tailcatrtc/build.py "$work/build"
uv run --offline --no-project python -I dist.py pack "$work/build" "$web" 1.0.0 "$work/t3lite.zip"
```

`pack` 输出整个 ZIP 的 SHA-256。请通过可信渠道独立传递摘要。版本接受一到四段数字及可选短横线后缀。输出文件须不存在。`build.py` 必须是默认完整构建，工具校验 `build.json` 格式、Go 版本、fixture 标记、当前 `tailcatrtc/manifest.json` 摘要、七个产物的哈希、RTC gzip 内容及 `go version -m` 的入口、构建标签、目标和 trimpath。上游清单变化后须重新构建。

Web 只接收已知根文件、带八字符哈希的 Vite 资源和指定 PDF.js 文件。合法源码映射、Vite 清单、两个站点关联文件明确跳过。其他未知文件、目录、链接、特殊文件、重复路径、已知私有文件名和常见敏感内容会导致失败。清单记录所有载荷的大小和 SHA-256。ZIP 使用固定时间、权限和排序，默认无压缩，避免压缩器版本差异。分发时可在 `pack` 命令末尾加 `--compress`，使用 DEFLATE 压缩可执行文件及网页资源，不重复压缩 gzip 等资源。压缩包仅携带 `tailcat.wasm.gz`，由内置安装器按清单的大小上限恢复并校验原始 WASM，安装后仍保留两种响应格式。不要直接解压代替安装。可重现性针对相同输入字节、工具版本（压缩模式包括 zlib）和版本号。验包在解压前限制总条目数 16,384、单文件 128 MiB、总展开大小 512 MiB。当前实现将整个包读入内存，需按展开大小预留数倍内存。

## 精简版资源边界

从空目录构建 Web，不要复用历史发布目录。打包器会拒绝已移除的设备 GLB 模型、Office 编辑和排版引擎以及它们的东亚字体，避免把旧构建残留带进发行包。若触发检查，请修正 Web 的依赖入口并重新构建，不要手工从已生成的网页中删除文件。DOCX、XLSX、PPTX 保留上传和下载，不再提供内置渲染；PDF 和终端使用各自独立的字体资源。

## 拿到 ZIP 后一条命令部署

从可信渠道单独获取 ZIP 的 SHA-256。将包放在自己控制的目录中，使用绝对物理路径，部署期间不要替换文件。Python 会先执行 ZIP 内的代码，必须先从包外核对摘要。在终端定义以下函数，之后每次仅需执行最后一行，替换路径和摘要。可从希望作为工作区的目录运行。

```sh
t3lite_deploy() (
  set -eu
  bundle=$1
  expected=$2
  shift 2
  actual=$(uv run --offline --no-project python -I -c 'import hashlib,sys; print(hashlib.file_digest(open(sys.argv[1],"rb"),"sha256").hexdigest())' "$bundle")
  test "$actual" = "$expected" || { printf '%s\n' 'ZIP SHA-256 不匹配' >&2; exit 1; }
  exec uv run --offline --no-project python -I "$bundle" deploy "$expected" "$@"
)
t3lite_deploy /path/to/t3lite.zip '<64 位小写 SHA-256>'
```

已有同版本可信工具时，可直接运行 `uv run --offline --no-project python -I dist.py deploy "$bundle" "$expected"`。没有 uv 的目标机可用已安装的 Python 3.11+ 解释器代替 `uv run --offline --no-project python`，保留 `-I`。

`deploy` 校验平台、包结构、清单和文件摘要，安装后以前台模式启动，首次由 Go 服务初始化 `~/.t3lite/data/` 下的身份和数据库。默认只绑定 `127.0.0.1` 动态端口，清除继承的访客地址、旧 RTC 开关、STUN 和传输调试变量，不注册系统服务、不启用移动端 Tailcat、不调整防火墙。首次启动等待监听事件最多 30 秒。检查匿名 `/api/auth/session` 响应和 Web 首页后打印包含 `healthy`、`version`、`pid`、`url` 的 JSON。按 Ctrl+C 停止。另开终端可用已验过的包重新探测。

```sh
uv run --offline --no-project python -I /path/to/t3lite.zip status
```

`status` 仅检查本用户通过 `deploy` 启动的前台实例，检查部署锁、PID 和上述两个本机 HTTP 接口。未运行或检查失败返回非零。它不验证登录、远程链路或配对。若启动中断，请先确认旧进程已退出，再重新执行部署。

### 按需启用移动端原生 Tailcat

每次启动都需显式追加 `--tailcat`。Go 服务在进程内启用 Tailcat，通过用户态网络提供同一服务。HTTP 仍只监听 `127.0.0.1` 的动态端口，无需开放公网服务端口。首次启用会在 `~/.t3lite/data/tailcat/` 创建本机密钥和区域状态，默认连接 Tailscale 公共中继 `derp1-all.tailscale.com`，以后复用本机保存的身份和区域。请先确认可访问该网络。发行包不携带构建者的身份或个人服务器配置。浏览器的 `--rtc-web` 独立配置，不会启用或改写原生 Tailcat。

已有配对时只加 `--tailcat`。需要新配对时，可在准备好手机后运行以下命令。

```sh
pair_dir=$(mktemp -d "$HOME/t3lite-pair.XXXXXXXX") &&
  t3lite_deploy /path/to/t3lite.zip '<64 位小写 SHA-256>' \
    --tailcat --tailcat-pairing-file "$pair_dir/link"
```

`--tailcat-pairing-file` 必须与 `--tailcat` 同用。指定 `~/.t3lite` 以外的新文件，使用无软链接的绝对路径，父目录须归当前用户所有且仅本人可访问。Go 以 `O_EXCL` 和 0600 权限创建文件，拒绝覆盖。链接默认有效 5 分钟，包含机密信息，请私下交给目标设备，使用后删除文件。即使后续健康检查失败也请检查并清理文件。部署输出不显示链接或凭据。

`deploy` 核对启动事件的 `tailcatEnabled`，健康检查仅覆盖本机服务。需要传输诊断时单独追加 `--transport-debug`，仅为本次服务设置 `T3LITE_TRANSPORT_DEBUG=1`，默认清除继承值。手动 `start` 仍只接受无参数或 `--json`。

### 升级与回退

保留旧版 ZIP 和可信摘要。待工作完成后停止旧进程，使用新版 ZIP 和摘要重复 `t3lite_deploy`。同一版本可重复部署，已有文件须与包一致，内容发生变化须发布新版本。首次接管已有数据或切换版本时，工具会在 Go 的 `master.lock` 下将 `userdata` 内环境身份、两个已知 SQLite 数据库及 WAL、SHM、journal 文件复制到私有的 `~/.t3lite/backup-*`，路径输出到标准错误。保留足够磁盘空间，备份含私密数据，由用户自行保管和清理。不要并行使用手动 `start`、管理或迁移命令。

数据库兼容时，停止新版后以旧版 ZIP 和原摘要再次运行 `t3lite_deploy`，即可同时切回旧二进制和 Web，继续使用当前数据。此流程适用于含 `deploy` 的版本。更早版本使用原来的 `start`。与 Go `master reload` 的在线 worker 更新不同，完整包切换需要停机，会更换 URL。备份不包含附件、配置或其他用户文件。涉及不兼容的数据库迁移时，应先停机另做完整 `data` 备份。恢复前保留当前数据副本，核对迁移说明和备份时间点，避免丢失新写入。工具不会自动回写数据库，启动失败也可能已经执行迁移。

### 可选的自有 DERP 和 STUN

默认不生成 RTC 配置。仅当已有自己管理的服务时，在部署命令后追加 `--rtc-web /absolute/path/rtc-web.json`。文件使用 Go 的原有格式，以下域名须替换，`stun` 可填空字符串。

```json
{"enabled":true,"derpHost":"derp.example.invalid","derpPort":443,"regionId":901,"stun":"stun:stun.example.invalid:3478","sharedBytesPerSec":524288}
```

配置只写入本机 `~/.t3lite/data/rtc-web.json`，权限 0600，不进入发行包。正式版 DERP 使用 443，Go 服务校验端点和预算。首次导入后若正常捕获到启动失败，工具移除本次新增配置。后续启动复用本地文件，拒绝通过参数覆盖不同的原配置。需要调整或禁用时停机编辑该文件，可改为 `{"enabled":false}`。此配置用于浏览器 RTC，用户启用后才可能使用相应外部服务。

## 仅验证或安装

先独立验证 ZIP 再执行内置 Python 程序。摘要的可信来源决定真实性，包内清单无法证明发布者身份。以下变量 `bundle` 指向本地文件，`expected` 来自可信渠道。也可用同版本的可信外部 `dist.py verify "$bundle" "$expected"` 或 `dist.py install "$bundle" "$expected"`，此时无需执行包内 Python 代码。

```sh
set -eu
actual=$(uv run --offline --no-project python -I -c 'import hashlib,sys; print(hashlib.file_digest(open(sys.argv[1],"rb"),"sha256").hexdigest())' "$bundle")
test "$actual" = "$expected"
uv run --offline --no-project python -I "$bundle" verify "$expected"
uv run --offline --no-project python -I "$bundle" install "$expected"
```

普通用户安装到 `~/.t3lite/releases/<版本>/`，校验完成后从临时目录原子改名。拒绝覆盖同版本、平台不符或目录权限不安全。服务不会自动启动。进入自己的工作目录，执行安装命令输出的 `start` 路径。首次运行时服务在 `~/.t3lite/data/` 生成环境身份和数据库，控制台打印 `127.0.0.1` 上动态分配的 URL。启动器清除继承的访客 URL，不开启 Tailcat，不注册系统服务。

升级时使用新版本包重复验包和安装。停止旧进程，备份私有数据，再从新版本的 `start` 启动。同一用户的版本共用数据目录。旧程序保留，数据库迁移后回退可能需要恢复原备份。不要同时启动两个版本访问同一份数据。

## 支持和验证

| 目标 | 正式构建与打包 | 本机安装、启动、升级 |
| --- | --- | --- |
| macOS arm64 | 已验证 | 已验证 |
| macOS amd64 | 已交叉构建 | 未验证 |
| Linux amd64 / arm64 | 已交叉构建 | 未验证 |
| Windows、其他架构、移动端 | 不提供安装包 | 不支持 |

交叉构建使用 `CGO_ENABLED=0` 和对应的 `GOOS`、`GOARCH` 运行上述构建脚本。现有 Go `internal/supervisor` 使用 darwin/linux 构建约束和 Unix 文件锁等接口。离线工具也依赖 POSIX 权限及 shell。这里没有覆盖系统服务、签名公证、远程联通、浏览器交互或第三方工具可用性。

```sh
uv run --offline --no-project python -I -B test_dist.py
TEST_BUILD="$work/build" TEST_WEB="$web" uv run --offline --no-project python -I -B test_dist.py
```

第一条运行 15 项单元测试，跳过 2 项真实产物测试。第二条运行全部 17 项。原生 Tailcat 仅用模拟服务验证参数、调试环境、配对路径限制和启动事件，不连接真实 DERP，也不验证手机配对。真实产物测试在临时 HOME 中重复打包、安装、启动回环服务、读取首页和 RTC 脚本，另以 `deploy` 执行首启、同版重启、升级、回退，检查状态、并发拒绝、身份、SQLite 测试记录和备份，并覆盖无效 RTC 配置。使用同一构建的两个版本号，未验证跨数据库结构迁移。仅占用动态本地端口，不使用已有服务或用户数据。

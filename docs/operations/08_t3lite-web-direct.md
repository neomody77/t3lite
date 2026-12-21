# Web 直连：Tailcat WASM + WireGuard over WebRTC

2026-12-18。选用锁定版本的本地补丁集，不依赖第三方 Tailfile 二进制。手机继续使用原生 Tailcat；Web 的第一批迁移范围为主环境已授权浏览器的签名附件上传和读取（含 Range），不增加公共网关。技术调研记录保留在下方。普通构建默认关闭此功能。

## 开发时如何判断数据走哪条路

以下开关默认关闭，只在本地输出诊断，不上传日志。Web 构建设置 `VITE_T3LITE_TRANSPORT_DEBUG=1`，App 的 JS 构建设置 `EXPO_PUBLIC_T3LITE_TRANSPORT_DEBUG=1`；浏览器控制台或 Android 的 ReactNativeJS 日志过滤 `[T3LiteTransport]`。Go 进程启动设置 `T3LITE_TRANSPORT_DEBUG=1`，详见[服务端诊断](../../server/cmd/t3lite/transport-debug.md)。

1. Web 先看 `dispatch`：8888 是附件或快照，8890 是直连 RPC；普通 HTTP(S) 或 WS(S) 可能仍在使用。`selection` 仅代表选择，不证明已发送。`path-state` 的 `readyMs` 从本次连接尝试开始计算，含 WASM、引导、拨号和鉴权，不等于 ICE 用时或页面加载时间。
2. 服务端从 `message.dispatch` 按匿名连接号查业务入口和累计读写量。App 的 `tailcat-probe` 是前台 DiscoPing 结果；master 的 `master_accept_path` 只代表接入瞬间。都不能替代发送时的路径证据。没有观测时保留 `unknown`，不要根据登录方式或 DERP 长连接猜测。
3. 验证短断需同时看 `paused` → `resumed`、同一代连接、文件哈希、执行次数和测试环境 HTTP/DERP 字节增量。短断默认保留 1500 ms，已提交写入不跨通道重放。双方支持时发送 1200 字节探针，仅作观测，不据此自动切到中转。

## 集成和发布顺序

1. 验证 `server/tools/tailcatrtc/manifest.json` 锁定的两个官方模块、差异补丁和输出文件哈希。构建脚本使用临时模块文件，不修改模块缓存、Android AAR、项目默认 go.mod 或长期 Tailcat 身份。使用带 Go 1.27.4 的本地 PATH 和已缓存依赖：

   ```sh
   cd server
   uv run --offline --no-project python -I tools/tailcatrtc/build.py /new/private/stage --test
   ```

   发布目录的 `t3lite` 是 worker，只有 `rtc/` 子目录放入 Web 根目录，含配套 `wasm_exec.js`、WASM、许可证及 gzip。Web 用 `VITE_RTC_ASSETS=tailcat` 构建。`--fixture` 生成的 `t3lite-fixture` 仅允许在隔离测试中使用，不得部署。不要同时启用 `T3LITE_RTC_ASSETS=1`；这是旧 Pion 对照实验的入口。
2. 在 worker 的私有 base 目录设置 `rtc-web.json`，权限 0600。以下域名为示例，必须替换为运维确认的自托管服务；同网测试可将 `stun` 设置为空字符串。不要放入网页目录。

   ```json
   {"enabled":true,"derpHost":"derp.example.org","derpPort":443,"regionId":901,"stun":"stun:stun.example.org:3479","sharedBytesPerSec":524288}
   ```

   `3479` 只是示例。指定支持标准 UDP Binding 和 XOR-MAPPED-ADDRESS 的可信服务，可与 DERP 同机、分端口。锁定版 derper 内建 STUN 要求特定 SOFTWARE 和末尾有效 FINGERPRINT，普通 Pion 请求即使加 FINGERPRINT 也会被忽略。不要复制其他 UDP socket 的映射，也不要仅凭超时判断防火墙拦截。该设置不改变 App 的 DERP 区域。

   Go 对 STUN 响应等待 2 秒；浏览器配置了 STUN 且已取得可用候选时，最多等 2 秒再发送当前应答，未取得候选时仍受协商总超时约束。不做 trickle，较晚到达的候选可能错过本轮。查看 `window.__t3liteAssetStats()` 时区分候选收集、实际选中路径和业务握手；有 srflx 不等于已直连，没有 srflx 也不代表 UDP 被封。跨网验收需结合实际候选对、业务请求成功和中转流量变化。

3. 先通过旧 master 隔离热切换、普通 HTTP 静态文件完整性、浏览器直连和强制降级，再通过 supervisor 更新 worker。确认 `committed`、目标 SHA、环境身份和未授权拒绝，再原子切换 Web 树，保留旧哈希资源。检查首页、入口 JS、SW、WASM 和 gzip 哈希。停用时先发布关闭直连的 Web，再设置 `enabled:false` 并重载 worker。不要通过回写数据库回退。
4. 仅在移动业务逻辑也发生兼容变动时另发 Android OTA。Web 的 Fork 本身不需要安装 App 或更新 AAR。

## 业务路径与验证范围

- 同源 `/api/rtc/tailcat` 只为满足 owner 权限的浏览器 Cookie 签发临时能力。虚拟 TCP 8888 和 8889 分别承载签名附件帧和协商，要求同一个 peer、短时令牌、正确角色和环境。不得向日志输出地址、令牌、原始 SDP 或签名 URL。
- 两端验证选中非中继 ICE 路径、探测应答和服务端可用状态后才开放业务。直连丢失时取消本代在途请求，不重放写入。HTTP fallback 与 DERP 分别限速，不代表所有方向共用一个硬上限。浏览器 Web Locks 可用时，同源同环境仅一页持有直连，其它标签使用受限中转。
- 浏览器控制台 `window.__t3liteAssetStats?.()` 用于本地诊断。必须同时看入口 HTTP 附件流量、DERP 数据增量和目标文件哈希。首次获取 WASM 仍需 HTTPS，刷新会产生少量 DERP 协商开销，未受 Service Worker 控制的原生下载可能仍走 HTTP。
- 隔离 Chromium + Go 标准 STUN 对照：默认权限下双方均收集到 srflx，实际选中 UDP prflx→host。稳定上传 1,410,031 字节、主动读取（含 4,444 字节 Range）1,414,475 字节，HTTP 附件和 DERP 接收增量均为零。刷新自动取图要单独计量：刷新后最终变为直连，不代表加载期间的图片也走了直连。
- 静默 STUN 对照：默认权限的隔离浏览器没有本地候选，自然回退成功；模拟媒体权限时可见 host，能提前结束收集并直连。后者仅作诊断，不要求用户授权麦克风或摄像头。强制 WebRTC 失败和引导 503 时也可回退。真实跨网、Safari/Firefox、移动浏览器及长期高并发仍需独立验收。

## 可选 RPC 与快照通道（P4–P6）

在 `VITE_RTC_ASSETS=tailcat` 的 Web 构建上分别启用 `VITE_RTC_RPC=on` 和 `VITE_RTC_SNAPSHOTS=on`。必须同时配套支持三路流的 WASM 和正式 `tailcatrtc` worker；不要只替换入口 JS。引导返回 `rpcVersion: 1` 或 `snapshotVersion: 1` 后才选用对应能力。已通过的隔离实验不代表线上已启用。

- 丢包处理：新 Web 在同源引导中发送 `X-T3lite-RTC-Max-Retransmits: 2`。新 Go 仅对该值启用无序 SCTP 最多两次重传，缺省或不识别的值仍用零次；浏览器只接收无序、未设生存期、重传上限为 0 或 2 的通道。`window.__t3liteAssetStats?.().maxRetransmits` 反映实际通道参数，不是实测重传次数。只补传底层数据包，不重新提交上传、RPC 或消息。该功能不应用于旧的独立 Pion 对照端点。
- RPC：只对已登录、同源主环境的 Cookie `/ws` 连接，在**新建连接**时选择已确认的直连。已有 WebSocket 不强制迁移。初次连接通常仍是 WSS；验收时先确认直连，再由隔离测试代理关闭并拒绝原 `/ws`，核实虚拟端口 8890 真正承载请求和响应。票据、DPoP、远程环境、未知参数、未就绪的连接使用原始构造器。选路完成后不因失败重复发送。
- 8890 与 8888、8889 共用临时 Tailcat peer；RPC 在服务端复用 bootstrap 已验证的 owner 会话及原 RPC 循环，握手绑定角色、环境和协议 2。连接随该代直连、租约或权限失效关闭。32 MiB 是单条 RPC 消息上限，不改变附件分帧限制。
- 快照：仅接收带客户端主环境标记的同源协议 2 GET。只转发 shell、thread 及其 bounded/history/transcript 视图，不注入任意 HTTP 头，不访问任意地址。通过 8888 沿用分帧和流控。无直连时不等待，保留原始 fetch；已派发的请求不重放。测试入口的快照结果不能外推到每个自然页面操作。
- 续传：仅限直连返回了内部版本标记的已存储附件，原响应已读部分后中断，可等待直连恢复最多 30 秒并请求一次剩余 Range。要求 206、版本、起止位置及长度匹配；普通工作区文件、取消、上传、无版本标记不自动续传。版本标记是受保护的文件元数据指纹，不是内容哈希，测试仍须比较文件 SHA-256。
- 缓存：RTC 静态文件按 gzip 和 identity 分开生成强 ETag。内容相同时，即使更换发布目录，也可用 `If-None-Match` 返回 304；浏览器仍须发起条件请求。复测包括 200、304 零正文、206，以及同长度同时间戳替换后的内容变化。

## 当前边界

- App 用 `packages/tailcat/mobile/mobile.go` 的 `DialTCPPort` 经本机转发到 `packages/tailcat/host/host.go` 的原生 Go TCP listener。`server/cmd/t3lite/main.go` 在 listener 上运行 `TailcatHandler`，继续使用应用会话、DPoP、WS 票据、权限与撤销检查。Tailcat 入网不等于业务登录。
- Web 的静态入口、登录、HTTP 快照、`/ws` RPC（会话、终端、工作区）、guest/peer SSE、签名附件 XHR 上传与 `/api/assets/` 媒体 GET/Range 分属不同路径。浏览器拿到字节流并不会自动改变 fetch、图片、视频和 WebSocket。附件适合作为第一项大流量对照；未采集线上流量排名。

## 路线 A：官方 Tailcat WASM

项目固定的上游为 [4b79d11c8e](https://github.com/tailscale/tailcat/blob/4b79d11c8ee9ea1010007a5b50a8dd6ad04f20b2/web/main_js.go#L5-L9)。浏览器经 WebSocket 接入 DERP；[上游实现说明](https://github.com/tailscale/tailcat/blob/4b79d11c8ee9ea1010007a5b50a8dd6ad04f20b2/tailcat.go#L1672-L1678) 和 [跟踪 issue #4](https://github.com/tailscale/tailcat/issues/4) 区分浏览器可连接与 UDP 直连。先核对 JS 暴露的流接口和自定义 DERP region，可在隔离环境用临时身份、自有测试 DERP 对现有 listener 验证业务层兼容。仅经 DERP 不计直连，不默认向网页下发宿主长期能力地址或 PSK。

### 官方 WASM 隔离验证结果

Node 24 运行锁定版本的官方 WASM。`tailcatDial({addr, port})` 返回 `read/write/close` 字节流；现有 `host.Address()` 已嵌入自定义 Region，不需另查 DERP map。使用临时身份、仅回环 TCP、自建测试 DERP Region 777，禁用 UDP、STUN 和端口映射。虚拟 TCP 3773 和 49173 两轮均返回 HTTP 200 `loopback-ok`，每轮记录一个原生 DERP 连接和一个 WASM WebSocket 连接。这证明了字节流互通，不证明浏览器环境、应用登录或直连；测试未向任何网页下发真实主机能力地址。即便 HTTP 转发字节归零，业务字节换到同机 DERP 仍不节省带宽。

## 路线 B：第三方 Tailfile 实验实现

[作者留言](https://github.com/tailscale/tailcat/issues/4#issuecomment-5855933494)不是官方支持承诺。以 [1fb9109507](https://github.com/tailfile/tailcat-wasm/tree/1fb91095078266ff576a0b0db22bcbce64383de4) 静态核查：

- [WASM 两端](https://github.com/tailfile/tailcat-wasm/blob/1fb91095078266ff576a0b0db22bcbce64383de4/wasm/main_js.go#L145-L147) 先走 Tailcat，在隧道内的虚拟 TCP 65534 做协商；[WebRTC](https://github.com/tailfile/tailcat-wasm/blob/1fb91095078266ff576a0b0db22bcbce64383de4/src/webrtc.ts#L481-L558) 用 DataChannel 传 WireGuard 数据报，不是直接传 HTTP。需要另一端也支持升级。
- [Tailcat 补丁](https://github.com/tailfile/tailcat-wasm/blob/1fb91095078266ff576a0b0db22bcbce64383de4/patches/tailcat.patch#L14-L22)增加 `NewPacketPath`，[Tailscale 补丁](https://github.com/tailfile/tailcat-wasm/blob/1fb91095078266ff576a0b0db22bcbce64383de4/patches/tailscale.patch#L124-L155) 接入 magicsock。我们的原生 listener 没有这些路径。可复用业务 TCP 接口，不代表现有原生端能接受 WebRTC 升级。退回 DERP 的持续传输必须另加预算，避免直连断开后大文件走中转。
- [构建记录](https://github.com/tailfile/tailcat-wasm/blob/1fb91095078266ff576a0b0db22bcbce64383de4/dist/build.json) 基于 Tailcat v0.7.0，不是我们使用的 v0.8.1 开发快照。仓库 `dist/tailcat.wasm.gz` 6,418,417 字节。核查时 main 只有两个提交，无 GitHub Release，包标 private，未见新增代码明确许可。不得直接复制、打包分发其代码或加载第三方预编译包；先确认授权、可复现构建和上游版本维护方案。

## 路线 C：隔离对照原型，不是上线决定

[Pion](https://github.com/pion/webrtc) 集成到同一 Go 进程，不另建公共服务。浏览器原生 WebRTC，现有同源 HTTPS POST `/api/rtc/offer` 完整 ICE 交换，短时凭证二次鉴权，限制签名附件读写。仅迁移附件；WS、SSE 和其他 HTTP 仍走原路径。页面在上传前选路，同源媒体读取借助 Service Worker；不得把已发送写操作自动切换重放。实验开关默认关闭：Web 构建 `VITE_RTC_ASSETS=on`，Go 启动 `T3LITE_RTC_ASSETS=1`；隔离同机测试不设 STUN。跨网需显式配置双方可达的自托管 STUN（`VITE_RTC_STUN_URL=stun:host:port`、`T3LITE_RTC_STUN=host:port`）。不启用 TURN。

### 隔离对照结果（2026-12-18）

同机 Chromium 隐私标签通过本地反代访问隔离 Go，启用实验开关。`getStats()` 观测到 `prflx → host`，1,410,031 字节 PNG 上传、刷新后完整读取及 4,444 字节 Range 读取均通过哈希核对。代理附件请求体和响应体均为 0 字节；3 次 offer 请求体合计 2,085 字节，响应体合计 6,550 字节。刷新期间出现一次关闭后重连，未发生附件回退。

新会话将信令强制为 503 后，代理收到了完整上传，刷新与 Range 读取内容正确。三个并发 1 MiB Range 请求中两个成功、一个返回 429，成功请求约 3.88 秒。该实验只证明指定附件路径在同机可绕过 HTTP 反代，未覆盖实际跨网、传输中断开、移动浏览器或 Tailcat WASM，未核算静态资源和其他业务在公网的总成本。

## 选择门槛

1. 先用无真实密钥的独立夹具验证官方浏览器到原生 Go TCP 的端口、身份绑定、撤销、登录、会话失效和自定义 DERP。第三方路线在授权可用后，需验证原生升级端、旧 App 共存、丢包与降级；不能将浏览器互连演示等同于原生互通。
2. 同样文件走基线、中转、直连、强制失败四种路径，核对 HTTP/WS 与 DERP 业务字节、ICE 选中候选对、文件哈希、CPU 和内存。验证 Range、断开、暂停、重连和不重复写入。信令与静态资源单列；同机代理计数不代表公网账单。具备条件再测同网、跨 NAT、移动网络及 Chrome/Edge、Firefox、Safari、移动浏览器；未测项明确标记。
3. 优先能保留现有 listener 且不分发长期密钥、不维护底层网络补丁、能控制中转流量的路径。若官方仅能 DERP、第三方无法兼容或缺授权，再评估是否采用内嵌式 Pion 适配。没有跨网数据前不承诺打洞成功率或上线。

# Windows 原生抓包

原项目用 Linux 的 `afpacket` 抓包。Windows 版在同一套解析逻辑上换了一个抓包来源：
用 **Npcap**（Wireshark 的驱动）实时抓本机网卡流量，再交给跨平台的 `Engine.process`。
其余（协议解析、密钥协商、Web 面板、SQLite、离线回放）全部复用，行为与 Linux 版一致。

## 快速开始（下载即用）

从 [Releases](https://github.com/yu234567/rocom-go-win/releases/latest) 下载
`rocom-go-windows-amd64.exe`，然后：

1. 安装 [Npcap 下载页](https://npcap.com/#download)（直链 <https://npcap.com/dist/npcap-1.79.exe>），
   安装时勾选 **Install Npcap in WinPcap API-compatible Mode**；
2. **双击 `rocom-go-windows-amd64.exe`** 即可（不传参数时默认按 `-iface auto` 实时抓包，
   自动选物理网卡；也可以显式传 `-iface <网卡>` 或 `-pcap <文件>` 回放）；
3. 打开 <http://localhost:4939>。

> exe 约 107MB 是正常的：宠物图标（webp，约 115MB 原始素材）编译期 embed 进二进制，
> 单文件即可离线启动，不依赖外部资源目录。
> exe 带应用图标与版本信息（`cmd/rocom-go/rocom-go.rc`，构建时由 windres 编成 `.syso`）。

## 前置

1. **安装 Npcap**（[下载页](https://npcap.com/#download) / [直链](https://npcap.com/dist/npcap-1.79.exe)），
   安装时勾选 **Install Npcap in WinPcap API-compatible Mode**。
   没有它 `-iface` 会报 `枚举网卡失败(是否已安装 Npcap?)`。
2. **管理员权限**：Npcap 抓包需要，程序本身不自动提权，请用管理员终端或右键"以管理员身份运行"。

## 构建

需要 cgo（gopacket 的 pcap 绑定）+ Npcap SDK。在 **WSL/Linux 里交叉编译**最省事：

```bash
# 一次性准备：mingw + Npcap SDK
apt-get install -y gcc-mingw-w64-x86-64
mkdir -p ~/npcap-sdk && cd ~/npcap-sdk
curl -sL https://npcap.com/dist/npcap-sdk-1.13.zip -o sdk.zip && unzip -q sdk.zip

export GOOS=windows GOARCH=amd64 CGO_ENABLED=1
export CC=x86_64-w64-mingw32-gcc
export CGO_CFLAGS="-I$HOME/npcap-sdk/Include"
export CGO_LDFLAGS="-L$HOME/npcap-sdk/Lib/x64 -lwpcap"
go build -o rocom-go.exe ./cmd/rocom-go
```

Windows 本机也可以编译，需要 Go + MinGW-w64（提供 gcc）+ 同样设置 `CGO_CFLAGS` / `CGO_LDFLAGS`
指向 SDK 的 `Include` / `Lib\x64`。

> 交叉编译的前提是 `rocom-go-parse` 用本地 `replace`（见仓库根 `go.mod`），
> Windows 抓包实现就在 `rocom-go-parse/capture/capture_windows.go`。

## 运行

```powershell
.\rocom-go.exe -iface auto
```

`auto` 会自动选第一张带非回环 IPv4 的网卡（物理网卡）。要看候选网卡，用一个不存在的名字：

```powershell
.\rocom-go.exe -iface nope
# 会列出: "\Device\NPF_{...}"(Realtek PCIe GbE Family Controller) ...
```

打开 <http://localhost:4939>。**顺序和 Linux 版一致**：先启动本工具，再让游戏建立连接
（登录/断网重连），然后**打开一次宠物仓库**触发宠物列表下发。密钥随连接落库（24h 有效），
之后同一条连接无需重新协商；游戏换服务器/重连后需要重新捕获新连接的密钥协商包。

## 与 Linux 版的差异

- **`-skip-self-ip` 在 Windows 下不生效**：Linux 版靠它去掉单臂网关 SNAT 产生的重复副本；
  Windows 本机抓包时游戏流量的源/目的 IP 就是本机 IP，若按本机 IP 去重会把真实流量全丢掉。
  故 `capture_windows.go` 不调用 `ignoreSelfIPs`，`skipIPs` 为空，`droppedBySelfIP` 恒为 false。
- **丢包统计**：Npcap 版没有实现 `PacketSeen/PacketDropped`，沿用 `stats_other.go` 的 0 值。
- 其余参数（`-port`、`-addr`、`-db`、`-pcap` 离线回放、`-tls` 等）两端通用。

## 更新游戏数据（名称/图标/蛋组/身高体重）

游戏版本更新后，新宠物在名称表里可能没有记录。数据源是游戏客户端 pak 包：

1. 按 [docs/unpack-2026-09.md](unpack-2026-09.md) 解包 `NRC/Content/ScriptC/Data/Bin/`
   下的配置文件（`PETBASE_CONF`、`MODEL_CONF`、本地化等）；
2. 更新 `internal/gamedata/data/names.json`（`species` / `petbase` / `images` / `egg_group`）
   和 `internal/gamedata/data/img/` 下的 webp；
3. 重新构建即可。`names.json` 与图片都是编译期 `embed` 进二进制的。

> 读取接口时会对历史数据做一次补齐：名字空时用品种名兜底、图片与蛋组/身高体重百分比按
> 当前 `names.json` 重算（见 `internal/pet` 的 `FillEggGroups` / `FillPetImage` /
> `FillSizePercentile`），因此补全静态数据后**无需重新抓包**，旧记录也会显示新名字/图/蛋组。

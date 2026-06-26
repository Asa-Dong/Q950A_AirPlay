# Q950A AirPlay Output 中文说明

这是一个“GNOME 插件 + 用户级 systemd 服务”的桌面音频转发工具。它会创建一个系统可见的虚拟输出 `airplay_q950a`，把 Linux 桌面音频通过 AirPlay 2 推送到 Samsung Soundbar Q950A。

## 项目组成

- Go 用户级服务：负责创建虚拟输出、连接 Q950A、AirPlay 2 会话、PTP、ALAC RTP 推流和 DBus 控制接口。
- GNOME Quick Settings 插件：负责菜单按钮，包括连接、断开、搜索设备、选择设备、调整渲染延迟。
- 用户级 systemd 服务：登录后启动控制服务，但默认不连接音箱；点击插件里的“连接”后才开始推流。

## 安装

需要这些命令可用：

```bash
go
pactl
setcap
systemctl --user
gnome-extensions
```

安装：

```bash
./scripts/install.sh
```

脚本会执行这些动作：

- 编译 Go 服务；
- 安装二进制到 `~/.local/bin/q950a-airplay-output`；
- 给二进制设置 `cap_net_bind_service`，用于绑定 PTP 需要的 UDP 319/320 低端口；
- 安装用户级服务到 `~/.config/systemd/user/q950a-airplay-output.service`；
- 安装 GNOME 插件到 `~/.local/share/gnome-shell/extensions/q950a-airplay-output@local/`；
- 启用并启动用户级服务；
- 尝试启用 GNOME 插件。

如果插件没有立即显示，先尝试禁用/启用扩展；仍不显示时，注销后重新登录一次。

## 卸载

```bash
./scripts/uninstall.sh
```

脚本会停止并禁用用户服务，禁用 GNOME 插件，并删除已安装的二进制、service 文件和插件目录。日志目录默认保留：

```text
~/.local/state/q950a-airplay-output/
```

## 日常使用

安装后打开 GNOME Quick Settings 里的 `Q950A AirPlay` 菜单。

- 点击“连接”：创建虚拟输出，自动把系统输出切到 `airplay_q950a`，然后连接 Q950A 开始推流。
- 点击“断开”：停止推流，并恢复到连接前的系统输出。
- “搜索”：扫描可用 AirPlay 目标。
- “输出源”：选择扫描到的 AirPlay 目标。
- “延迟”：调整 AirPlay RTP 渲染延迟，默认 2000 ms。

音量策略：

- 系统音量控制虚拟输出 `airplay_q950a`；
- 默认音量是 20%；
- AirPlay 接收端音量固定为 0 dB，避免系统音量和音箱音量双重衰减。

## 服务管理

查看状态：

```bash
systemctl --user status q950a-airplay-output
```

查看日志：

```bash
journalctl --user -u q950a-airplay-output -f
```

重启服务：

```bash
systemctl --user restart q950a-airplay-output
```

插件通过 DBus 连接这个服务：

```text
org.q950a.AirPlayOutput
/org/q950a/AirPlayOutput
```

## 开发命令

运行测试：

```bash
go test ./...
```

扫描设备：

```bash
go run ./cmd/q950a-airplay-output scan
```

只创建虚拟输出用于排查：

```bash
go run ./cmd/q950a-airplay-output ensure-sink
```

## 常见问题

### 虚拟输出没有出现

确认用户服务正在运行：

```bash
systemctl --user status q950a-airplay-output
```

手动检查 sink：

```bash
pactl list short sinks
```

不要用 `sudo` 运行服务。它必须运行在当前桌面用户的 PipeWire/PulseAudio 会话里。

### PTP 端口绑定失败

重新给安装后的二进制设置 capability：

```bash
sudo setcap cap_net_bind_service=+ep ~/.local/bin/q950a-airplay-output
```

每次重新编译并覆盖二进制后，都需要重新设置这个 capability。`scripts/install.sh` 已经会自动处理。

### 有连接但没有声音

看日志里是否有这些关键步骤：

```text
RECORD accepted
SETPEERS accepted
SETUP stream accepted
PTP master started
starting encrypted ALAC RTP
```

如果这些都有，但仍然没声音，检查系统当前输出是不是 `airplay_q950a`：

```bash
pactl info
```

### 插件菜单没有更新

重新启用扩展：

```bash
gnome-extensions disable q950a-airplay-output@local
gnome-extensions enable q950a-airplay-output@local
```

GNOME Shell 有时会缓存扩展代码；如果菜单仍是旧的，注销后重新登录。

## 相关文档

- AirPlay/Q950A 协议细节：[docs/protocol-notes.md](docs/protocol-notes.md)
- 英文排障记录：[docs/troubleshooting.md](docs/troubleshooting.md)

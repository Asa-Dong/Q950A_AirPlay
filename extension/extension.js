import { Extension } from 'resource:///org/gnome/shell/extensions/extension.js';
import * as Main from 'resource:///org/gnome/shell/ui/main.js';
import * as QuickSettings from 'resource:///org/gnome/shell/ui/quickSettings.js';
import * as PopupMenu from 'resource:///org/gnome/shell/ui/popupMenu.js';
import * as Slider from 'resource:///org/gnome/shell/ui/slider.js';
import Gio from 'gi://Gio';
import GObject from 'gi://GObject';
import St from 'gi://St';
import Clutter from 'gi://Clutter';

const AirPlayInterface = `
<node>
  <interface name="org.q950a.AirPlayOutput">
    <method name="Connect">
      <arg name="status" type="s" direction="out" />
    </method>
    <method name="Disconnect">
      <arg name="status" type="s" direction="out" />
    </method>
    <method name="Scan">
      <arg name="targets" type="as" direction="out" />
    </method>
    <method name="SelectTarget">
      <arg name="name" type="s" direction="in" />
      <arg name="status" type="s" direction="out" />
    </method>
    <method name="SetRenderDelayMS">
      <arg name="ms" type="i" direction="in" />
      <arg name="status" type="s" direction="out" />
    </method>
    <method name="SetVolumePercent">
      <arg name="percent" type="i" direction="in" />
      <arg name="status" type="s" direction="out" />
    </method>
    <method name="SetMaxVolumePercent">
      <arg name="percent" type="i" direction="in" />
      <arg name="status" type="s" direction="out" />
    </method>
    <method name="Status">
      <arg name="status" type="s" direction="out" />
    </method>
  </interface>
</node>
`;

const AirPlayProxy = Gio.DBusProxy.makeProxyWrapper(AirPlayInterface);

function unpackVariant(result) {
    while (result && typeof result.deep_unpack === 'function')
        result = result.deep_unpack();
    while (result && typeof result.unpack === 'function')
        result = result.unpack();
    return result;
}

function unpackDBusResult(result) {
    result = unpackVariant(result);
    if (Array.isArray(result) && result.length === 1)
        return unpackVariant(result[0]);
    return result;
}

function parseStatus(status) {
    status = unpackDBusResult(status);
    if (typeof status !== 'string')
        throw new Error(`unexpected status result: ${String(status)}`);

    const out = {};
    for (const part of status.split(' ')) {
        const idx = part.indexOf('=');
        if (idx > 0)
            out[part.slice(0, idx)] = part.slice(idx + 1);
    }

    // DBus 状态以空格分隔字段，但设备名本身也允许包含空格。
    const targetMatch = status.match(/(?:^|\s)target=(.*?)(?=\s+sink=|$)/);
    if (targetMatch)
        out.target = targetMatch[1];

    return out;
}

function cleanDeviceName(name) {
    if (!name) return '';
    let s = name.trim();
    if (s.endsWith('.')) s = s.slice(0, -1);
    const suffixes = ['._airplay._tcp.local', '._raop._tcp.local', '._airplay._tcp', '._raop._tcp', '.local'];
    for (const suffix of suffixes) {
        if (s.toLowerCase().endsWith(suffix)) {
            s = s.slice(0, s.length - suffix.length);
            break;
        }
    }
    const atIdx = s.indexOf('@');
    if (atIdx >= 0) {
        s = s.slice(atIdx + 1);
    }
    return s.trim();
}

const AirPlayToggle = GObject.registerClass(
class AirPlayToggle extends QuickSettings.QuickMenuToggle {
    _init() {
        super._init({
            title: 'Q950A AirPlay',
            iconName: 'audio-speakers-symbolic',
            toggleMode: false,
        });

        this._proxy = new AirPlayProxy(Gio.DBus.session, 'org.q950a.AirPlayOutput', '/org/q950a/AirPlayOutput');
        this.menu.setHeader('audio-speakers-symbolic', 'Q950A AirPlay', '');

        this._cachedTargets = [];
        this._currentStatus = {};
        this._scanRequests = 0;
        this._pendingDeviceAction = null;

        // 1. 设备列表（蓝牙直排样式）
        this._deviceSection = new PopupMenu.PopupMenuSection();
        this.menu.addMenuItem(this._deviceSection);

        this.menu.addMenuItem(new PopupMenu.PopupSeparatorMenuItem());

        // 2. 最大音量设置（在延迟上面）
        this._addMaxVolumeMenu();

        // 3. 延迟设置
        this._addLatencyMenu();

        this.menu.connect('open-state-changed', (menu, isOpen) => {
            if (isOpen) {
                // 打开插件时先展示缓存列表，然后自动后台刷新状态和重新搜索列表
                this._renderDeviceList();
                this._refreshStatus();
                this._scan();
            }
        });

        this._refreshStatus();
        this._scan();
    }

    _item(label, callback) {
        const item = new PopupMenu.PopupMenuItem(label);
        item.connect('activate', callback);
        return item;
    }

    _addMaxVolumeMenu() {
        this._maxVolumeMenu = new PopupMenu.PopupSubMenuMenuItem('最大音量');

        // 1. 滑块项
        const sliderItem = new PopupMenu.PopupBaseMenuItem({ activate: false });
        sliderItem.set_style('padding: 8px 16px; align-items: center;');
        const sliderRow = new St.BoxLayout({ vertical: false, x_expand: true });
        sliderRow.set_style('spacing: 12px; width: 100%; align-items: center;');

        this._maxVolumeSlider = new Slider.Slider(1.0);
        this._maxVolumeSlider.x_expand = true;

        this._maxVolumeValLabel = new St.Label({
            text: '100%',
            style_class: 'popup-menu-item-subtitle',
            style: 'min-width: 44px; text-align: right;',
        });

        sliderRow.add_child(this._maxVolumeSlider);
        sliderRow.add_child(this._maxVolumeValLabel);
        sliderItem.add_child(sliderRow);
        this._maxVolumeMenu.menu.addMenuItem(sliderItem);

        this._maxVolumeSlider.connect('notify::value', () => {
            if (this._isUpdatingMaxVolumeSlider) return;
            const pct = Math.round(this._maxVolumeSlider.value * 100);
            this._maxVolumeValLabel.text = `${pct}%`;
        });
        this._maxVolumeSlider.connect('drag-end', () => {
            const pct = Math.round(this._maxVolumeSlider.value * 100);
            this._proxy.SetMaxVolumePercentRemote(pct, (status, error) => this._updateFromCallback(status, error));
        });

        this._maxVolumeMenu.menu.addMenuItem(new PopupMenu.PopupSeparatorMenuItem());

        // 2. 快捷选项
        for (const pct of [20, 40, 60, 80, 100]) {
            this._maxVolumeMenu.menu.addMenuItem(this._item(`${pct}%`, () => {
                this._proxy.SetMaxVolumePercentRemote(pct, (status, error) => this._updateFromCallback(status, error));
            }));
        }

        this.menu.addMenuItem(this._maxVolumeMenu);
        this._setMaxVolumeLabel();
    }

    _setMaxVolumeLabel() {
        const maxVol = this._currentStatus.max_volume_percent;
        if (maxVol !== undefined && maxVol !== '') {
            const pct = parseInt(maxVol, 10);
            if (!isNaN(pct)) {
                this._maxVolumeMenu.label.text = `最大音量  ${pct}%`;
                this._maxVolumeValLabel.text = `${pct}%`;
                this._isUpdatingMaxVolumeSlider = true;
                this._maxVolumeSlider.value = pct / 100.0;
                this._isUpdatingMaxVolumeSlider = false;
                return;
            }
        }
        this._maxVolumeMenu.label.text = '最大音量';
    }

    _addLatencyMenu() {
        this._latencyMenu = new PopupMenu.PopupSubMenuMenuItem('延迟');
        for (const ms of [500, 1000, 1500, 2000, 2500]) {
            this._latencyMenu.menu.addMenuItem(this._item(`${ms} ms`, () => {
                this._proxy.SetRenderDelayMSRemote(ms, (status, error) => this._updateFromCallback(status, error));
            }));
        }
        this.menu.addMenuItem(this._latencyMenu);
        this._setLatencyLabel();
    }

    _setLatencyLabel() {
        const latency = this._currentStatus.latency_ms;
        this._latencyMenu.label.text = latency !== undefined && latency !== ''
            ? `延迟  ${latency} ms`
            : '延迟';
    }

    _renderDeviceList() {
        this._deviceSection.removeAll();

        const targets = this._cachedTargets || [];
        const currentTargetRaw = this._currentStatus.target || '';
        const currentTargetClean = cleanDeviceName(currentTargetRaw);
        const state = this._currentStatus.state || 'disconnected';

        const uniqueNames = [];
        const seen = new Set();

        if (currentTargetClean) {
            uniqueNames.push(currentTargetClean);
            seen.add(currentTargetClean.toLowerCase());
        }

        for (const line of targets) {
            const parts = line.split('\t');
            const rawName = parts[0];
            const clean = cleanDeviceName(rawName);
            if (!clean) continue;

            const key = clean.toLowerCase();
            if (!seen.has(key)) {
                seen.add(key);
                uniqueNames.push(clean);
            }
        }

        if (uniqueNames.length === 0) {
            const label = this._scanRequests > 0 ? '正在查找设备…' : '未找到设备';
            const emptyItem = new PopupMenu.PopupMenuItem(label, { reactive: false });
            this._deviceSection.addMenuItem(emptyItem);
            return;
        }

        for (const name of uniqueNames) {
            const isCurrent = (name.toLowerCase() === currentTargetClean.toLowerCase());
            const isStreaming = isCurrent && (state === 'streaming');
            const isConnecting = isCurrent && (state === 'connecting');
            const pendingAction = this._pendingDeviceAction;
            const isPendingDevice = pendingAction?.name.toLowerCase() === name.toLowerCase();

            let actionText = '连接';
            if (isPendingDevice && pendingAction.action === 'disconnecting') {
                actionText = '正在断开…';
            } else if (isPendingDevice || isConnecting) {
                actionText = '连接中…';
            } else if (isStreaming) {
                actionText = '已连接';
            }

            // 禁用菜单项自身的 activate 信号，避免 Quick Settings 在点击后收起。
            const item = new PopupMenu.PopupBaseMenuItem({ activate: false });
            item.reactive = !pendingAction;
            item.can_focus = !pendingAction;
            const row = new St.BoxLayout({ vertical: false, x_expand: true });
            row.set_style('spacing: 8px; width: 100%; align-items: center;');

            const icon = new St.Icon({
                icon_name: 'audio-speakers-symbolic',
                icon_size: 16,
            });
            const nameLabel = new St.Label({
                text: name,
                x_expand: true,
            });

            const actionLabel = new St.Label({
                text: actionText,
                style_class: 'popup-menu-item-subtitle',
            });
            if (isStreaming && !isPendingDevice) {
                actionLabel.set_style('color: #3584e4; font-weight: bold;');
            } else if (isPendingDevice || isConnecting) {
                actionLabel.set_style('color: #e5a50a;');
            }

            row.add_child(icon);
            row.add_child(nameLabel);
            row.add_child(actionLabel);
            item.add_child(row);

            const activateDevice = () => {
                if (isStreaming) {
                    this._disconnectDevice(name);
                } else if (isConnecting || pendingAction) {
                    return;
                } else {
                    this._connectDevice(name);
                }
            };

            item.connect('button-release-event', () => {
                activateDevice();
                return Clutter.EVENT_STOP;
            });
            item.connect('key-press-event', (actor, event) => {
                const key = event.get_key_symbol();
                if (key !== Clutter.KEY_space && key !== Clutter.KEY_Return)
                    return Clutter.EVENT_PROPAGATE;
                activateDevice();
                return Clutter.EVENT_STOP;
            });

            this._deviceSection.addMenuItem(item);
        }
    }

    _scan() {
        this._scanRequests++;
        this._renderDeviceList();
        this._proxy.ScanRemote((targets, error) => {
            this._scanRequests--;
            if (error) {
                this._setError(error);
                this._renderDeviceList();
                return;
            }
            targets = unpackDBusResult(targets) || [];
            this._cachedTargets = targets;
            this._renderDeviceList();
        });
    }

    _connectDevice(name) {
        this._pendingDeviceAction = { name, action: 'connecting' };
        this._renderDeviceList();
        this._proxy.SelectTargetRemote(name, (status, selectErr) => {
            if (selectErr) {
                this._finishDeviceAction(null, selectErr);
                return;
            }
            this._proxy.ConnectRemote((connStatus, connErr) => {
                this._finishDeviceAction(connStatus, connErr);
            });
        });
    }

    _disconnectDevice(name) {
        this._pendingDeviceAction = { name, action: 'disconnecting' };
        this._renderDeviceList();
        this._proxy.DisconnectRemote((status, error) => {
            this._finishDeviceAction(status, error);
        });
    }

    _finishDeviceAction(status, error) {
        this._pendingDeviceAction = null;
        this._updateFromCallback(status, error);
        if (!status || error)
            this._renderDeviceList();
    }

    _refreshStatus() {
        this._proxy.StatusRemote((status, error) => this._updateFromCallback(status, error));
    }

    _updateFromCallback(status, error) {
        if (error) {
            this._setError(error);
            return;
        }
        try {
            status = unpackDBusResult(status);
            if (status)
                this._setStatus(status);
        } catch (e) {
            this._setError(e);
        }
    }

    _setStatus(status) {
        const parsed = parseStatus(status);
        this._currentStatus = parsed;
        this.subtitle = parsed.state || 'unknown';
        this.checked = parsed.state === 'streaming';
        this._setMaxVolumeLabel();
        this._setLatencyLabel();
        this._renderDeviceList();
    }

    _setError(error) {
        this._pendingDeviceAction = null;
        this.subtitle = 'error';
        this._renderDeviceList();
    }
});

export default class AirPlayOutputExtension extends Extension {
    enable() {
        this._indicator = new QuickSettings.SystemIndicator();
        this._toggle = new AirPlayToggle();
        this._indicator.quickSettingsItems.push(this._toggle);
        Main.panel.statusArea.quickSettings.addExternalIndicator(this._indicator);
    }

    disable() {
        this._indicator.quickSettingsItems.forEach(item => item.destroy());
        this._indicator.destroy();
        this._indicator = null;
        this._toggle = null;
    }
}

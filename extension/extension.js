import { Extension } from 'resource:///org/gnome/shell/extensions/extension.js';
import * as Main from 'resource:///org/gnome/shell/ui/main.js';
import * as QuickSettings from 'resource:///org/gnome/shell/ui/quickSettings.js';
import * as PopupMenu from 'resource:///org/gnome/shell/ui/popupMenu.js';
import Gio from 'gi://Gio';
import GObject from 'gi://GObject';
import St from 'gi://St';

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
    return out;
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

        this._statusLabel = new St.Label({ text: '未连接' });
        const statusItem = new PopupMenu.PopupBaseMenuItem({ reactive: false, can_focus: false });
        statusItem.add_child(this._statusLabel);
        this.menu.addMenuItem(statusItem);

        const actionItem = new PopupMenu.PopupBaseMenuItem({ reactive: false, can_focus: false });
        const actionRow = new St.BoxLayout({ vertical: false, x_expand: true });
        actionRow.set_style('spacing: 8px; padding: 0 4px;');
        actionRow.add_child(this._button('media-playback-start-symbolic', '连接', () => this._callStatus('ConnectRemote')));
        actionRow.add_child(this._button('media-playback-stop-symbolic', '断开', () => this._callStatus('DisconnectRemote')));
        actionRow.add_child(this._button('view-refresh-symbolic', '搜索', () => this._scan()));
        actionItem.add_child(actionRow);
        this.menu.addMenuItem(actionItem);

        this._targetsMenu = new PopupMenu.PopupSubMenuMenuItem('输出源');
        this.menu.addMenuItem(this._targetsMenu);

        this.menu.addMenuItem(new PopupMenu.PopupSeparatorMenuItem());
        this._addLatencyMenu();

        this.menu.connect('open-state-changed', (menu, isOpen) => {
            if (isOpen)
                this._refreshStatus();
        });
        this._refreshStatus();
    }

    _button(iconName, labelText, callback) {
        const btn = new St.Button({
            style_class: 'button',
            x_expand: true,
            can_focus: true,
        });
        btn.set_style('padding: 6px;');

        const content = new St.BoxLayout({ vertical: false });
        content.set_style('spacing: 6px;');
        content.add_child(new St.Icon({
            icon_name: iconName,
            icon_size: 16,
        }));
        content.add_child(new St.Label({ text: labelText }));
        btn.set_child(content);
        btn.connect('clicked', callback);
        return btn;
    }

    _item(label, callback) {
        const item = new PopupMenu.PopupMenuItem(label);
        item.connect('activate', callback);
        return item;
    }

    _addLatencyMenu() {
        const menu = new PopupMenu.PopupSubMenuMenuItem('延迟');
        for (const ms of [500, 1000, 1500, 2000, 2500]) {
            menu.menu.addMenuItem(this._item(`${ms} ms`, () => {
                this._proxy.SetRenderDelayMSRemote(ms, (status, error) => this._updateFromCallback(status, error));
            }));
        }
        this.menu.addMenuItem(menu);
    }

    _scan() {
        this._targetsMenu.menu.removeAll();
        this._proxy.ScanRemote((targets, error) => {
            if (error) {
                this._setError(error);
                return;
            }
            targets = unpackDBusResult(targets) || [];
            if (!targets.length) {
                this._targetsMenu.menu.addMenuItem(new PopupMenu.PopupMenuItem('未找到设备'));
                return;
            }
            for (const line of targets) {
                const [name, service, host, port] = line.split('\t');
                const item = this._item(`${name}  ${host}:${port}`, () => {
                    this._proxy.SelectTargetRemote(name, (status, selectError) => this._updateFromCallback(status, selectError));
                });
                item.label_actor.clutter_text.set_line_wrap(true);
                item._airplayService = service;
                this._targetsMenu.menu.addMenuItem(item);
            }
        });
    }

    _callStatus(method) {
        this._proxy[method]((status, error) => this._updateFromCallback(status, error));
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
        this.subtitle = parsed.state || 'unknown';
        this.checked = parsed.state === 'streaming';
        this._statusLabel.text = `状态: ${parsed.state || '-'}  延迟: ${parsed.latency_ms || '-'} ms`;
    }

    _setError(error) {
        this.subtitle = 'error';
        this._statusLabel.text = `错误: ${error.message || error}`;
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

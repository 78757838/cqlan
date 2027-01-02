'use strict';
'require view';
'require fs';
'require ui';
'require poll';

/*
 * CQ-LAN 网关客户端 LuCI 页面（OpenWrt）
 * 菜单：服务 → CQ-LAN 网关
 * 数据来源：cqgw status/show --json（经 rpcd file.exec），变更经 cqgw set / cqgw import 写回 config.json。
 */

var CFG_PATH = '/etc/cqlan-gateway/config.json';
var CQGW_BIN = '/usr/bin/cqgw';
var INIT_SCRIPT = '/etc/init.d/cqgw';
var INVITE_TMP = '/tmp/cqlan-invite.json';

var STATE_TEXT = { connected: '已连接', connecting: '连接中', disconnected: '未连接', stopped: '已停止' };
var STATE_STYLE = {
	connected: 'background:#e6f4ea;color:#1e6b34;border:1px solid #a8d5b5',
	connecting: 'background:#fff4e0;color:#8a5300;border:1px solid #f0c36d',
	disconnected: 'background:#fdecea;color:#a61b1b;border:1px solid #efb3ad',
	stopped: 'background:#f0f0f0;color:#555555;border:1px solid #cccccc'
};
var ACT_TEXT = { activated: '已绑定设备', pending: '待激活', legacy: '旧版未绑定' };

function run(cmd, args) {
	return fs.exec(cmd, args || []).then(function(res) {
		return {
			code: (res && typeof res.code === 'number') ? res.code : -1,
			stdout: (res && res.stdout) ? String(res.stdout) : '',
			stderr: (res && res.stderr) ? String(res.stderr) : ''
		};
	}).catch(function(err) {
		return { code: -1, stdout: '', stderr: String((err && err.message) || err) };
	});
}

function parseJSON(s) {
	try { return JSON.parse(s); } catch (e) { return null; }
}

function fmtDuration(sec) {
	sec = Math.max(0, Number(sec) || 0);
	var d = Math.floor(sec / 86400), h = Math.floor(sec % 86400 / 3600),
	    m = Math.floor(sec % 3600 / 60), s = Math.floor(sec % 60);
	if (d) return d + ' 天 ' + h + ' 小时 ' + m + ' 分';
	if (h) return h + ' 小时 ' + m + ' 分';
	if (m) return m + ' 分 ' + s + ' 秒';
	return s + ' 秒';
}

function normList(s) {
	return String(s || '').split(/[\s,]+/).filter(Boolean).join(',');
}

function listText(arr) {
	return Array.isArray(arr) ? arr.join(', ') : '';
}

return view.extend({
	// 页面自带按钮，不显示 LuCI 底部默认的「保存并应用 / 保存 / 重置」。
	handleSave: null,
	handleSaveApply: null,
	handleReset: null,

	load: function() {
		return Promise.all([ this.readStatus(), this.readConfig() ]).then(function() {
			return true;
		});
	},

	readStatus: function() {
		var self = this;
		return run(CQGW_BIN, [ 'status', '--json', '--config', CFG_PATH ]).then(function(r) {
			var st = parseJSON(r.stdout);
			if (!st) {
				st = { state: 'unknown', last_error: (r.stderr || r.stdout || ('退出码 ' + r.code)).trim() };
			}
			self._status = st;
		});
	},

	readConfig: function() {
		var self = this;
		return run(CQGW_BIN, [ 'show', '--json', '--config', CFG_PATH ]).then(function(r) {
			self._cfg = parseJSON(r.stdout) || {};
		});
	},

	setMsg: function(el, text, isErr) {
		if (!el) return;
		el.textContent = text || '';
		el.style.color = isErr ? '#a61b1b' : 'var(--muted)';
	},

	render: function() {
		var self = this;
		this._statusArea = E('div', {});
		this.paintStatus();

		poll.add(function() {
			return self.readStatus().then(function() {
				self.paintStatus();
			});
		}, 8);

		return E('div', { 'class': 'cqlan-view' }, [
			E('h2', {}, _('CQ-LAN 网关')),
			E('p', { 'class': 'cbi-section-descr' },
				_('本机网关客户端的状态与配置。状态每 8 秒自动刷新；保存后写入 /etc/cqlan-gateway/config.json 并通知守护进程重载。')),
			this._statusArea,
			this.renderConfig(),
			this.renderInvite()
		]);
	},

	paintStatus: function() {
		if (!this._statusArea) return;
		var st = this._status || {};
		var state = st.state || 'unknown';
		var stateTxt = STATE_TEXT[state] || state;
		var stateCss = STATE_STYLE[state] || 'background:#eeeeee;color:#333333;border:1px solid #cccccc';

		var badge = E('span', {
			'style': 'display:inline-block;padding:2px 10px;border-radius:11px;font-size:13px;font-weight:600;' + stateCss
		}, stateTxt);

		var row = function(k, v) {
			return E('tr', { 'class': 'tr' }, [
				E('td', { 'class': 'td left', 'style': 'width:32%;color:var(--muted)' }, k),
				E('td', { 'class': 'td left' }, (v == null || v === '') ? '—' : v)
			]);
		};

		var infoTable = E('table', { 'class': 'table' }, [
			row(_('状态'), E('span', {}, [ badge, ' ', E('span', { 'style': 'color:var(--muted);font-size:12px' }, 'v' + (st.client_version || '?')) ])),
			row(_('站点名称'), st.name),
			row(_('服务端'), st.server),
			row(_('隧道 IP'), st.tunnel_ip ? (st.tunnel_ip + (st.hub_tun ? '  →  服务端 ' + st.hub_tun : '')) : ''),
			row(_('外层网卡'), st.srcif),
			row(_('本机局域网'), (st.lan_if || '—') + (st.lan_ip ? '  ' + st.lan_ip : '')),
			row(_('允许局域网访问'), st.allow_lan ? _('开启') : _('关闭')),
			row(_('设备激活'), ACT_TEXT[st.activation] || st.activation),
			row(_('密钥指纹'), st.key_fingerprint),
			row(_('防火墙后端'), st.firewall_backend),
			row(_('隧道进程'), 'PID ' + (st.rawgre_pid || '—') + '（' + _('已重启') + ' ' + (st.rawgre_restarts || 0) + ' 次）'),
			row(_('运行时长'), fmtDuration(st.uptime_seconds)),
			row(_('最近错误'), st.last_error ? E('span', { 'style': 'color:#a61b1b' }, st.last_error) : '')
		]);

		var routes = Array.isArray(st.routes) ? st.routes : [];
		var routeBlock = E('div', {}, [
			E('p', { 'class': 'cbi-section-descr' },
				_('来源：') + (st.routes_source || '—') + '  ·  rev ' + (st.routes_rev != null ? st.routes_rev : '—') +
				(st.routes_synced_at ? '  ·  ' + _('同步于') + ' ' + st.routes_synced_at : '')),
			routes.length
				? E('div', { 'style': 'display:flex;flex-wrap:wrap;gap:6px' }, routes.map(function(r) {
					return E('code', {
						'style': 'padding:2px 7px;border-radius:4px;background:#eef2f7;color:#1f3b57;font-size:12.5px'
					}, r);
				}))
				: E('div', { 'class': 'cbi-section-descr' }, _('暂无路由')),
			st.routes_error
				? E('div', { 'style': 'color:#a61b1b;margin-top:6px;font-size:13px' }, _('路由错误：') + st.routes_error)
				: ''
		]);

		var probes = Array.isArray(st.probes) ? st.probes : [];
		var probeTable = probes.length
			? E('table', { 'class': 'table' }, [
				E('tr', { 'class': 'tr table-titles' }, [
					E('th', { 'class': 'th' }, _('目标')),
					E('th', { 'class': 'th' }, _('结果')),
					E('th', { 'class': 'th' }, _('延迟')),
					E('th', { 'class': 'th' }, _('时间'))
				])
			].concat(probes.map(function(p) {
				return E('tr', { 'class': 'tr' }, [
					E('td', { 'class': 'td left' }, p.target || '—'),
					E('td', { 'class': 'td left', 'style': p.ok ? 'color:#1e6b34' : 'color:#a61b1b' }, p.ok ? _('可达') : _('不可达')),
					E('td', { 'class': 'td left' }, p.ok ? (Number(p.rtt_ms).toFixed(1) + ' ms') : '—'),
					E('td', { 'class': 'td left' }, p.checked_at || '—')
				]);
			})))
			: E('div', { 'class': 'cbi-section-descr' }, _('暂无探测结果'));

		var nodes = [
			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('连接状态')),
				infoTable
			]),
			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('路由')),
				routeBlock
			]),
			E('div', { 'class': 'cbi-section' }, [
				E('h3', {}, _('连通性探测')),
				probeTable
			])
		];

		while (this._statusArea.firstChild)
			this._statusArea.removeChild(this._statusArea.firstChild);
		for (var i = 0; i < nodes.length; i++)
			this._statusArea.appendChild(nodes[i]);
	},

	renderConfig: function() {
		var self = this;
		var cfg = this._cfg || {};

		var field = function(id, title, value, desc, placeholder) {
			return E('div', { 'class': 'cbi-value' }, [
				E('label', { 'class': 'cbi-value-title', 'for': id }, title),
				E('div', { 'class': 'cbi-value-field' }, [
					E('input', {
						'type': 'text',
						'id': id,
						'class': 'cbi-input-text',
						'value': (value == null) ? '' : String(value),
						'placeholder': placeholder || ''
					}),
					desc ? E('div', { 'class': 'cbi-value-description' }, desc) : ''
				])
			]);
		};

		var allowAttrs = { 'type': 'checkbox', 'id': 'f-allow', 'class': 'cbi-checkbox' };
		if (cfg.allow_lan)
			allowAttrs.checked = 'checked';

		this._msgCfg = E('div', { 'class': 'cbi-value-description', 'style': 'min-height:18px' });

		return E('div', { 'class': 'cbi-section' }, [
			E('h3', {}, _('共享与网络设置')),
			E('p', { 'class': 'cbi-section-descr' },
				_('保存后 cqgw 会通知运行中的守护进程重载。身份字段（服务端、隧道 IP、密钥、激活码）请用下方「导入新邀请」。')),

			E('div', { 'class': 'cbi-value' }, [
				E('label', { 'class': 'cbi-value-title' }, _('允许虚拟局域网访问本机局域网')),
				E('div', { 'class': 'cbi-value-field' }, [
					E('input', allowAttrs),
					E('div', { 'class': 'cbi-value-description' },
						_('allow_lan：开启后 cqgw 在 fw4 维护 cqlan_gw zone 与 SNAT，其它站点可访问本路由 LAN 下的设备'))
				])
			]),
			field('f-lancidrs', _('本地局域网网段'), listText(cfg.lan_cidrs),
				_('逗号分隔，例如 192.168.200.0/24'), '192.168.200.0/24'),
			field('f-srcif', _('外层网卡'), cfg.srcif || '',
				_('留空自动探测'), 'pppoe-wan'),
			field('f-lanif', _('局域网网卡'), cfg.lan_if || '',
				_('留空自动探测'), 'br-lan'),
			field('f-lanip', _('局域网 IP 覆盖'), cfg.lan_ip || '',
				_('留空自动探测'), '192.168.200.254'),
			field('f-probes', _('连通性探测目标'), listText(cfg.probe_targets),
				_('逗号分隔 IP，例如 100.100.100.1'), '100.100.100.1'),
			field('f-dns', _('DNS 解析服务器'), cfg.dns_resolver || '', '', '223.5.5.5'),
			field('f-mtu', _('MTU'), (cfg.mtu != null) ? cfg.mtu : '', _('1280–1500'), '1400'),
			field('f-keepalive', _('Keepalive'), cfg.keepalive || '', _('例如 10s'), '10s'),
			E('div', { 'class': 'cbi-value' }, [
				E('label', { 'class': 'cbi-value-title', 'for': 'f-routes' }, _('远端路由')),
				E('div', { 'class': 'cbi-value-field' }, [
					E('textarea', {
						'id': 'f-routes',
						'class': 'cbi-input-textarea',
						'rows': '3',
						'style': 'width:100%'
					}, listText(cfg.routes)),
					E('div', { 'class': 'cbi-value-description' }, _('逗号分隔；启用路由同步时以服务端下发（rev）为准'))
				])
			]),
			E('div', { 'class': 'cbi-page-actions', 'style': 'display:flex;gap:8px;flex-wrap:wrap;align-items:center' }, [
				E('button', {
					'type': 'button',
					'class': 'btn cbi-button cbi-button-apply important',
					'click': function() { self.saveConfig(); }
				}, _('保存并应用')),
				E('button', {
					'type': 'button',
					'class': 'btn cbi-button cbi-button-action',
					'click': function() { self.restartService(); }
				}, _('重启网关服务')),
				E('button', {
					'type': 'button',
					'class': 'btn cbi-button cbi-button-reset',
					'click': function() { window.location.reload(); }
				}, _('重新读取')),
				this._msgCfg
			])
		]);
	},

	saveConfig: function() {
		var self = this;
		var cfg = this._cfg || {};
		var byId = function(id) {
			var el = document.getElementById(id);
			return el ? String(el.value || '').trim() : '';
		};
		var pairs = [];

		var allowEl = document.getElementById('f-allow');
		if (allowEl && (!!allowEl.checked !== !!cfg.allow_lan))
			pairs.push('allow_lan=' + (allowEl.checked ? 'true' : 'false'));

		var listField = function(id, key, cur) {
			var v = normList(byId(id));
			var c = normList(listText(cur));
			if (v !== c)
				pairs.push(key + '=' + v);
		};
		listField('f-lancidrs', 'lan_cidrs', cfg.lan_cidrs);
		listField('f-probes', 'probe_targets', cfg.probe_targets);
		listField('f-routes', 'routes', cfg.routes);

		var strField = function(id, key, cur) {
			var v = byId(id);
			var c = (cur == null) ? '' : String(cur).trim();
			if (v !== c)
				pairs.push(key + '=' + v);
		};
		strField('f-srcif', 'srcif', cfg.srcif);
		strField('f-lanif', 'lan_if', cfg.lan_if);
		strField('f-lanip', 'lan_ip', cfg.lan_ip);
		strField('f-dns', 'dns_resolver', cfg.dns_resolver);
		strField('f-mtu', 'mtu', cfg.mtu);
		strField('f-keepalive', 'keepalive', cfg.keepalive);

		if (!pairs.length) {
			self.setMsg(self._msgCfg, _('没有改动'), false);
			return;
		}
		self.setMsg(self._msgCfg, _('正在保存…'), false);
		run(CQGW_BIN, [ 'set', '--config', CFG_PATH ].concat(pairs)).then(function(r) {
			if (r.code !== 0) {
				self.setMsg(self._msgCfg, _('保存失败：') + (r.stderr || r.stdout || ('退出码 ' + r.code)).trim(), true);
				return;
			}
			self.setMsg(self._msgCfg, _('已保存并通知守护进程重载'), false);
			ui.addNotification(null, E('p', {}, _('CQ-LAN 设置已保存并应用。')), 'info');
			return Promise.all([ self.readConfig(), self.readStatus() ]).then(function() {
				self.paintStatus();
			});
		});
	},

	restartService: function() {
		var self = this;
		self.setMsg(self._msgCfg, _('正在重启网关服务…'), false);
		run(INIT_SCRIPT, [ 'restart' ]).then(function(r) {
			if (r.code !== 0) {
				self.setMsg(self._msgCfg, _('重启失败：') + (r.stderr || r.stdout || ('退出码 ' + r.code)).trim(), true);
				return;
			}
			self.setMsg(self._msgCfg, _('网关服务已重启，隧道将在数秒内重建'), false);
			setTimeout(function() {
				Promise.all([ self.readStatus() ]).then(function() {
					self.paintStatus();
				});
			}, 2500);
		});
	},

	renderInvite: function() {
		var self = this;
		this._msgInv = E('div', { 'class': 'cbi-value-description', 'style': 'min-height:18px' });
		this._inviteArea = E('textarea', {
			'id': 'f-invite',
			'class': 'cbi-input-textarea',
			'rows': '4',
			'style': 'width:100%',
			'placeholder': 'cqlan://v1/... 或 .cqlan 文件内容'
		});

		return E('div', { 'class': 'cbi-section' }, [
			E('h3', {}, _('导入新邀请')),
			E('p', { 'class': 'cbi-section-descr' },
				_('粘贴 cqlan:// 链接或 .cqlan 文件内容（JSON）。导入会覆盖身份配置并按邀请里的 allow_lan 重置开关，随后重启网关服务；已绑定设备需先在服务端后台「解绑设备」。')),
			this._inviteArea,
			E('div', { 'class': 'cbi-page-actions' }, [
				E('button', {
					'type': 'button',
					'class': 'btn cbi-button cbi-button-action important',
					'click': function() { self.importInvite(); }
				}, _('导入并重启')),
				this._msgInv
			])
		]);
	},

	importInvite: function() {
		var self = this;
		var text = String((this._inviteArea && this._inviteArea.value) || '').trim();
		if (!text) {
			self.setMsg(self._msgInv, _('请粘贴邀请内容'), true);
			return;
		}
		self.setMsg(self._msgInv, _('正在导入…'), false);

		var doImport = function() {
			var isLink = (text.indexOf('cqlan://') === 0);
			var args = isLink
				? [ 'import', '--link', text, '--config', CFG_PATH ]
				: [ 'import', INVITE_TMP, '--config', CFG_PATH ];
			return run(CQGW_BIN, args).then(function(r) {
				if (r.code !== 0) {
					self.setMsg(self._msgInv, _('导入失败：') + (r.stderr || r.stdout || ('退出码 ' + r.code)).trim(), true);
					return;
				}
				return run(INIT_SCRIPT, [ 'restart' ]).then(function(r2) {
					if (r2.code !== 0) {
						self.setMsg(self._msgInv, _('邀请已导入，但重启服务失败：') + (r2.stderr || r2.stdout || ('退出码 ' + r2.code)).trim(), true);
						return;
					}
					self.setMsg(self._msgInv, _('已导入并重启服务'), false);
					ui.addNotification(null, E('p', {}, _('邀请已导入，网关服务已重启。')), 'info');
					setTimeout(function() { window.location.reload(); }, 1500);
				});
			});
		};

		if (text.indexOf('cqlan://') === 0)
			return doImport();

		fs.write(INVITE_TMP, text, 384).then(doImport).catch(function(err) {
			self.setMsg(self._msgInv, _('写入临时文件失败：') + String((err && err.message) || err), true);
		});
	}
});

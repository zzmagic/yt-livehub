(() => {
  const state = {
    activeTab: 'tasks',
    nodes: [],
    tasks: [],
    events: [],
    videos: [],
    transfers: [],
    selectedVideoNode: '',
    activeXHRs: {},
    videoPollTimer: null,
    timer: null,
  };

  const $ = (id) => document.getElementById(id);

  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function toast(msg, type = 'ok') {
    const el = document.createElement('div');
    el.className = `toast ${type}`;
    el.textContent = msg;
    $('toast-root').appendChild(el);
    setTimeout(() => el.remove(), 3800);
  }

  async function api(path, opts = {}) {
    const res = await fetch(path, {
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', ...(opts.headers || {}) },
      ...opts,
    });
    const text = await res.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch { data = { error: text }; }
    if (res.status === 401 && path !== '/api/v1/auth/login') {
      showLogin();
      throw new Error('请重新登录');
    }
    if (!res.ok) {
      const err = new Error(data?.error || `HTTP ${res.status}`);
      err.status = res.status;
      err.code = data?.code || '';
      err.details = data?.details;
      throw err;
    }
    return data;
  }

  function showLogin() {
    stopAutoRefresh();
    $('app-view').classList.add('hidden');
    $('login-view').classList.remove('hidden');
    $('login-password').focus();
  }

  function showApp(version) {
    $('login-view').classList.add('hidden');
    $('app-view').classList.remove('hidden');
    if (version) $('app-version').textContent = version;
    refreshAll();
    startAutoRefresh();
  }

  function startAutoRefresh() {
    stopAutoRefresh();
    if ($('auto-refresh-toggle').checked) {
      state.timer = setInterval(refreshAll, 5000);
    }
  }

  function stopAutoRefresh() {
    if (state.timer) {
      clearInterval(state.timer);
      state.timer = null;
    }
  }

  function statusBadge(s) {
    const map = {
      online: ['badge-green', '在线'],
      streaming: ['badge-green', '推流中'],
      starting: ['badge-blue', '启动中'],
      deploying: ['badge-blue', '部署中'],
      stopping: ['badge-blue', '停止中'],
      reconnecting: ['badge-amber', '重连中'],
      waiting: ['badge-purple', '等待/冷却'],
      fallback: ['badge-cyan', '视频垫播中'],
      offline: ['badge-red', '离线'],
      deploy_failed: ['badge-red', '部署失败'],
      error: ['badge-red', '错误'],
      idle: ['badge-gray', '待机'],
      pending: ['badge-gray', '未部署'],
    };
    const [cls, label] = map[s] || ['badge-gray', s || '-'];
    return `<span class="badge ${cls}">${esc(label)}</span>`;
  }

  function fmtUptime(sec) {
    if (!sec || sec <= 0) return '-';
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }

  function fmtTime(iso) {
    if (!iso) return '-';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString('zh-CN', { hour12: false });
  }

  async function refreshAll() {
    try {
      const [ov, nodesRes, tasksRes] = await Promise.all([
        api('/api/v1/overview'),
        api('/api/v1/nodes'),
        api('/api/v1/tasks'),
      ]);
      state.nodes = nodesRes.nodes || [];
      state.tasks = tasksRes.tasks || [];
      renderOverview(ov);
      renderNodes();
      renderTasks();
      syncVideoNodeSelector();
      if (state.activeTab === 'events') {
        await refreshEvents();
      }
      if (state.activeTab === 'videos' && state.selectedVideoNode) {
        await refreshVideos(true);
      }
    } catch (e) {
      if (e.message !== '请重新登录') console.error(e);
    }
  }

  function fmtBytes(b) {
    if (!b || b <= 0) return '0 B';
    if (b >= 1024 * 1024 * 1024) return (b / (1024 * 1024 * 1024)).toFixed(2) + ' GB';
    if (b >= 1024 * 1024) return (b / (1024 * 1024)).toFixed(1) + ' MB';
    if (b >= 1024) return (b / 1024).toFixed(1) + ' KB';
    return `${b} B`;
  }

  function syncVideoNodeSelector() {
    const sel = $('video-node-select');
    if (!sel) return;
    const prev = state.selectedVideoNode || sel.value;
    if (!state.nodes.length) {
      sel.innerHTML = `<option value="">暂无 VPS 节点</option>`;
      state.selectedVideoNode = '';
      return;
    }
    sel.innerHTML = state.nodes
      .map((n) => `<option value="${n.id}">${esc(n.name)} (${esc(n.host)} · ${esc(n.status)})</option>`)
      .join('');
    if (prev && state.nodes.some((n) => n.id === prev)) {
      sel.value = prev;
    } else {
      const online = state.nodes.find((n) => n.status === 'online');
      sel.value = online ? online.id : state.nodes[0].id;
    }
    state.selectedVideoNode = sel.value;
  }

  async function refreshVideos(silent = false) {
    const nodeID = $('video-node-select').value || state.selectedVideoNode;
    if (!nodeID) {
      state.videos = [];
      state.transfers = [];
      renderVideos();
      return;
    }
    state.selectedVideoNode = nodeID;
    try {
      const res = await api(`/api/v1/nodes/${nodeID}/videos`);
      state.videos = res.files || [];
      state.transfers = res.transfers || [];
      renderVideos();
      renderTransfers();
      updateVideoFastPoller();
    } catch (e) {
      if (!silent) toast(`获取视频目录失败：${e.message}`, 'err');
    }
  }

  function updateVideoFastPoller() {
    const hasRunning = state.transfers.some((t) => t.status === 'running') || Object.keys(state.activeXHRs).length > 0;
    if (hasRunning && !state.videoPollTimer) {
      state.videoPollTimer = setInterval(() => {
        if (state.selectedVideoNode) refreshVideos(true);
      }, 650);
    } else if (!hasRunning && state.videoPollTimer) {
      clearInterval(state.videoPollTimer);
      state.videoPollTimer = null;
    }
  }

  function renderTransfers() {
    const wrap = $('video-transfers-wrap');
    const list = $('video-transfers-list');
    if (!state.transfers.length) {
      wrap.classList.add('hidden');
      list.innerHTML = '';
      return;
    }
    wrap.classList.remove('hidden');
    list.innerHTML = state.transfers.map((tr) => {
      const kindLabel = tr.kind === 'upload' ? '本地上传' : 'VPS 下载';
      const statusMap = {
        running: ['badge-blue', '传输中'],
        done: ['badge-green', '已完成'],
        error: ['badge-red', '失败'],
        canceled: ['badge-gray', '已取消'],
      };
      const [bCls, bLabel] = statusMap[tr.status] || ['badge-gray', tr.status];
      const pct = tr.total_bytes > 0 ? Math.min(100, tr.percent || 0) : (tr.status === 'done' ? 100 : 100);
      const sizeText = tr.total_bytes > 0
        ? `${fmtBytes(tr.transferred_bytes)} / ${fmtBytes(tr.total_bytes)} (${pct.toFixed(1)}%)`
        : `${fmtBytes(tr.transferred_bytes)}`;
      const speedText = tr.status === 'running' && tr.speed_mb_per_sec > 0 ? ` · ${tr.speed_mb_per_sec.toFixed(2)} MB/s` : '';
      return `
        <div class="transfer-item">
          <div class="transfer-head">
            <div>
              <span class="chip">${kindLabel}</span>
              <strong>${esc(tr.filename)}</strong>
              <span class="badge ${bCls}">${bLabel}</span>
            </div>
            <div class="inline-actions">
              <span class="mono muted">${esc(sizeText + speedText)}</span>
              ${tr.status === 'running'
                ? `<button class="btn btn-danger btn-sm" onclick="app.cancelTransfer('${tr.id}')">取消</button>`
                : ''}
            </div>
          </div>
          <div class="progress-bar">
            <div class="progress-fill ${tr.status}" style="width:${pct}%"></div>
          </div>
          ${tr.error ? `<div class="text-red" style="font-size:12px;margin-top:4px">${esc(tr.error)}</div>` : ''}
        </div>
      `;
    }).join('');
  }

  function renderVideos() {
    const tb = $('videos-tbody');
    if (!state.selectedVideoNode) {
      tb.innerHTML = `<tr><td colspan="5" class="muted" style="text-align:center;padding:24px;">请先添加并部署 VPS 节点</td></tr>`;
      return;
    }
    if (!state.videos.length) {
      tb.innerHTML = `<tr><td colspan="5" class="muted" style="text-align:center;padding:24px;">该 VPS 的 /opt/yt-livehub/videos/ 目录下暂无视频，可在上方本地上传或 URL 直下</td></tr>`;
      return;
    }
    tb.innerHTML = state.videos.map((f) => `
      <tr>
        <td><strong>${esc(f.name)}</strong></td>
        <td class="mono">${esc(f.path)}</td>
        <td class="mono">${fmtBytes(f.size_bytes)}</td>
        <td class="mono">${fmtTime(f.mod_time)}</td>
        <td>
          <div class="actions">
            <button class="btn btn-primary btn-sm" onclick="app.createTaskFromVideo('${esc(f.name)}', '${esc(f.path)}')">去创建推流</button>
            <button class="btn btn-ghost btn-sm" onclick="app.checkVideoCodec('${esc(f.path)}')">编码检测</button>
            <button class="btn btn-danger btn-sm" onclick="app.deleteVideo('${esc(f.name)}')">删除</button>
          </div>
        </td>
      </tr>
    `).join('');
  }

  async function loadTaskVideoPicker(nodeID) {
    const pickers = [$('task-video-picker'), $('task-fallback-picker')].filter(Boolean);
    if (!pickers.length) return;
    if (!nodeID) {
      pickers.forEach((p) => { p.innerHTML = `<option value="">-- 请先选择目标 VPS 节点 --</option>`; });
      return;
    }
    pickers.forEach((p) => { p.innerHTML = `<option value="">加载中...</option>`; });
    try {
      const res = await api(`/api/v1/nodes/${nodeID}/videos`);
      const files = res.files || [];
      if (!files.length) {
        pickers.forEach((p) => { p.innerHTML = `<option value="">-- 该 VPS 素材库暂无文件，可手动输入或去“视频素材”上传 --</option>`; });
        return;
      }
      const opts = `<option value="">-- 快速选择该 VPS 素材库中的视频 (${files.length} 个) --</option>` +
        files.map((f) => `<option value="${esc(f.path)}">${esc(f.name)} (${fmtBytes(f.size_bytes)})</option>`).join('');
      pickers.forEach((p) => { p.innerHTML = opts; });
    } catch {
      pickers.forEach((p) => { p.innerHTML = `<option value="">-- 暂无法读取素材库（节点未在线），可手动填写路径 --</option>`; });
    }
  }

  async function refreshEvents() {
    const et = $('event-filter').value;
    const qs = et ? `?entity_type=${encodeURIComponent(et)}&limit=150` : '?limit=150';
    const res = await api('/api/v1/events' + qs);
    state.events = res.events || [];
    renderEvents();
  }

  function renderOverview(ov) {
    $('stat-nodes').textContent = `${ov.online_nodes} / ${ov.total_nodes}`;
    $('stat-streaming').textContent = ov.streaming_tasks;
    $('stat-reconnecting').textContent = ov.reconnecting_tasks;
    $('stat-error').textContent = ov.error_tasks;

    const banner = $('missing-bin-banner');
    if (ov.missing_binaries && ov.missing_binaries.length > 0) {
      banner.classList.remove('hidden');
      banner.innerHTML = `<strong>待上传二进制未就绪：</strong>缺少 ${ov.missing_binaries.map(esc).join('、')}。请运行 <code>make build-agent</code> 生成 <code>stream-agent</code> 后再部署 VPS（ffmpeg 默认由 VPS 端自动高速下载最新版）。`;
    } else {
      banner.classList.add('hidden');
    }
  }

  function renderNodes() {
    const tb = $('nodes-tbody');
    if (!state.nodes.length) {
      tb.innerHTML = `<tr><td colspan="7" class="muted" style="text-align:center;padding:28px;">暂无 VPS 节点，请点击右上角“添加 VPS 节点”开始</td></tr>`;
      return;
    }
    tb.innerHTML = state.nodes.map((n) => {
      const m = n.metrics;
      const metricsStr = m
        ? `内存 ${m.mem_used_mb}/${m.mem_total_mb}MB (${m.mem_percent}%) · CPU ${m.cpu_percent}% · 任务 ${n.active_tasks}`
        : `活跃任务 ${n.active_tasks}`;
      const tags = (n.tags || []).map((t) => `<span class="chip">${esc(t)}</span>`).join(' ');
      const deployInfo = n.deploy_progress
        ? `<span class="mono" style="color:#7dd3fc">${esc(n.deploy_progress)}</span>`
        : (n.last_deploy_error
          ? `<span class="text-red truncate" style="display:inline-block" title="${esc(n.last_deploy_error)}">${esc(n.last_deploy_error)}</span>`
          : (n.last_deploy_at ? fmtTime(n.last_deploy_at) : '-'));
      return `
        <tr>
          <td>
            <div><strong>${esc(n.name)}</strong> ${tags}</div>
            ${n.note ? `<div class="muted">${esc(n.note)}</div>` : ''}
          </td>
          <td class="mono">${esc(n.ssh_user)}@${esc(n.host)}:${n.ssh_port}</td>
          <td>${statusBadge(n.status)}</td>
          <td class="mono">${esc(metricsStr)}</td>
          <td class="mono">
            <div>agent: ${esc(n.agent_version || '-')}</div>
            <div class="muted truncate" title="${esc(n.ffmpeg_version || '')}">${esc(n.ffmpeg_version || '-')}</div>
          </td>
          <td>${deployInfo}</td>
          <td>
            <div class="actions">
              <button class="btn btn-primary btn-sm" onclick="app.deployNode('${n.id}', false)">部署</button>
              <button class="btn btn-ghost btn-sm" onclick="app.testSSH('${n.id}')">测试SSH</button>
              <button class="btn btn-ghost btn-sm" onclick="app.openNodeModal('${n.id}')">编辑</button>
              <button class="btn btn-ghost btn-sm" onclick="app.resetHostKey('${n.id}')">重置指纹</button>
              <button class="btn btn-danger btn-sm" onclick="app.deleteNode('${n.id}')">删除</button>
            </div>
          </td>
        </tr>
      `;
    }).join('');
  }

  function renderTasks() {
    const tb = $('tasks-tbody');
    if (!state.tasks.length) {
      tb.innerHTML = `<tr><td colspan="9" class="muted" style="text-align:center;padding:28px;">暂无推流任务，请先部署 VPS 节点再新建推流任务</td></tr>`;
      return;
    }
    tb.innerHTML = state.tasks.map((t) => {
      const isRunning = t.desired_state === 'running' || ['starting', 'streaming', 'reconnecting', 'waiting', 'fallback'].includes(t.runtime_state);
      const rate = t.bitrate_kbps > 0
        ? `${t.bitrate_kbps.toFixed(0)} kbps · ${t.fps ? t.fps.toFixed(1) + 'fps' : ''} · ${fmtUptime(t.uptime_sec)}`
        : (t.uptime_sec > 0 ? fmtUptime(t.uptime_sec) : '-');
      const errCell = t.last_error
        ? `<a href="javascript:void(0)" class="text-red truncate" style="display:inline-block" onclick="app.showTaskLog('${t.id}')" title="${esc(t.last_error)}">${esc(t.last_error)}</a>`
        : '-';
      const keyCell = t.has_stream_key
        ? `<span class="mono">${esc(t.stream_key_masked)}</span>`
        : `<span class="badge badge-amber">未填写</span>`;
      const dySub = t.source_type === 'douyin'
        ? [
            t.anchor_name ? `主播: ${t.anchor_name}` : '',
            t.douyin_quality || 'ORIGIN',
            t.douyin_record_enabled ? '1h录播' : '',
            t.douyin_offline_action === 'replay' ? '下播播录播' : (t.douyin_offline_action === 'video' ? '下播播指定视频' : '下播停止'),
          ].filter(Boolean).join(' · ')
        : `${t.copy_codec ? '-c copy' : '转码'} ${t.loop_enabled ? '· 循环' : ''}`;
      const recordHint = t.latest_record_path
        ? `<div class="muted mono truncate" title="最新录播: ${esc(t.latest_record_path)}">录播: ${esc(t.latest_record_path.split('/').pop())}</div>`
        : '';
      return `
        <tr>
          <td>
            <strong>${esc(t.name)}</strong>
            <div class="muted">${esc(dySub)}</div>
            ${recordHint}
          </td>
          <td>${esc(t.node_name || t.node_id)}</td>
          <td>
            <div class="chip" style="display:inline-block;margin-bottom:2px">${esc(t.source_type)}</div>
            <div class="mono truncate" title="${esc(t.source_path)}">${esc(t.source_path)}</div>
          </td>
          <td>${keyCell}</td>
          <td>${statusBadge(t.runtime_state)}</td>
          <td class="mono">${esc(rate)}</td>
          <td class="mono">${t.reconnect_count}</td>
          <td>${errCell}</td>
          <td>
            <div class="actions">
              ${isRunning
                ? `<button class="btn btn-danger btn-sm" onclick="app.stopTask('${t.id}')">停止</button>`
                : `<button class="btn btn-success btn-sm" onclick="app.startTask('${t.id}')">启动</button>`}
              <button class="btn btn-ghost btn-sm" onclick="app.openTaskModal('${t.id}')">编辑</button>
              <button class="btn btn-danger btn-sm" onclick="app.deleteTask('${t.id}', ${isRunning})">删除</button>
            </div>
          </td>
        </tr>
      `;
    }).join('');
  }

  function renderEvents() {
    const tb = $('events-tbody');
    if (!state.events.length) {
      tb.innerHTML = `<tr><td colspan="4" class="muted" style="text-align:center;padding:24px;">暂无事件日志</td></tr>`;
      return;
    }
    const levelMap = { info: 'badge-blue', warn: 'badge-amber', error: 'badge-red' };
    tb.innerHTML = state.events.map((ev) => `
      <tr>
        <td class="mono" style="white-space:nowrap">${fmtTime(ev.created_at)}</td>
        <td><span class="badge ${levelMap[ev.level] || 'badge-gray'}">${esc(ev.level)}</span></td>
        <td class="mono">${esc(ev.entity_type)}/${esc(ev.event_type)}</td>
        <td>
          <div>${esc(ev.message)}</div>
          ${ev.detail_json ? `<div class="muted mono truncate" title="${esc(ev.detail_json)}">${esc(ev.detail_json)}</div>` : ''}
        </td>
      </tr>
    `).join('');
  }

  function openModal(id) { $(id).classList.remove('hidden'); }
  function closeModal(id) { $(id).classList.add('hidden'); }

  function toggleAuthFields() {
    const isPK = $('node-auth-type').value === 'private_key';
    $('node-pk-field').classList.toggle('hidden', !isPK);
  }

  function syncDouyinOfflineUI() {
    const act = $('task-douyin-offline').value;
    $('douyin-fallback-video-wrap').classList.toggle('hidden', act !== 'video');
  }

  function syncTaskSourceUI() {
    const st = $('task-source-type').value;
    const isRemote = st === 'remote_url';
    const isDouyin = st === 'douyin';
    $('wrap-loop').classList.toggle('hidden', isRemote || isDouyin);
    $('wrap-read-native').classList.toggle('hidden', isDouyin);
    $('btn-check-file').classList.toggle('hidden', isRemote || isDouyin);
    $('btn-probe-douyin').classList.toggle('hidden', !isDouyin);
    $('task-video-picker-wrap').classList.toggle('hidden', st !== 'local_file');
    $('douyin-task-options').classList.toggle('hidden', !isDouyin);
    if (isDouyin) {
      $('task-loop').checked = false;
      $('task-read-native').checked = false;
      $('task-source-path').placeholder = 'https://live.douyin.com/80017709309 或纯数字房间号';
      syncDouyinOfflineUI();
    } else if (isRemote) {
      $('task-loop').checked = false;
      $('task-read-native').checked = false;
      $('task-source-path').placeholder = 'https://example.com/live.m3u8 或 rtmp://...';
    } else if (st === 'playlist') {
      $('task-source-path').placeholder = '/opt/yt-livehub/videos/playlist.txt';
    } else {
      $('task-source-path').placeholder = '/opt/yt-livehub/videos/loop.mp4';
    }
  }

  const app = {
    openNodeModal(id = '') {
      $('node-form').reset();
      $('node-form-error').classList.add('hidden');
      $('node-id').value = id;
      if (id) {
        const n = state.nodes.find((x) => x.id === id);
        if (!n) return;
        $('node-modal-title').textContent = '编辑 VPS 节点';
        $('node-name').value = n.name;
        $('node-host').value = n.host;
        $('node-port').value = n.ssh_port;
        $('node-user').value = n.ssh_user;
        $('node-auth-type').value = n.auth_type || 'password';
        $('node-listen-addr').value = n.agent_listen_addr || '127.0.0.1:18080';
        $('node-tags').value = (n.tags || []).join(', ');
        $('node-note').value = n.note || '';
        $('node-pw-hint').textContent = n.has_password ? '（留空则保持原密码不变）' : '';
        $('node-pk-hint').textContent = n.has_private_key ? '（留空则保持原私钥不变）' : '';
      } else {
        $('node-modal-title').textContent = '添加 VPS 节点';
        $('node-port').value = 22;
        $('node-user').value = 'root';
        $('node-listen-addr').value = '127.0.0.1:18080';
        $('node-pw-hint').textContent = '';
        $('node-pk-hint').textContent = '';
      }
      toggleAuthFields();
      openModal('node-modal');
    },

    async testSSH(id) {
      toast('正在测试 SSH 连通性...');
      try {
        const res = await api(`/api/v1/nodes/${id}/test-ssh`, { method: 'POST' });
        toast(`SSH 连接成功：${res.uname}`);
      } catch (e) {
        toast(`SSH 连接失败：${e.message}`, 'err');
      }
    },

    async resetHostKey(id) {
      if (!confirm('确认重置该节点的 SSH Host Key 指纹？（仅在 VPS 重装系统后使用）')) return;
      try {
        await api(`/api/v1/nodes/${id}/reset-host-key`, { method: 'POST' });
        toast('已重置指纹');
        refreshAll();
      } catch (e) {
        toast(e.message, 'err');
      }
    },

    async deployNode(id, forceRestart = false) {
      toast(forceRestart ? '正在强制重启并部署 stream-agent...' : '正在 SSH 自动部署（实时进度见节点行）...');
      // 部署期间开启 1 秒高频刷新，实时展示 VPS 下载与上传进度。
      const fastPoll = setInterval(refreshAll, 1000);
      refreshAll();
      try {
        const res = await api(`/api/v1/nodes/${id}/deploy`, {
          method: 'POST',
          body: JSON.stringify({ force_restart: forceRestart }),
        });
        toast(res.skipped_restart ? '部署校验完成（无变更，零断流）' : '部署成功，节点已在线');
        $('detail-modal-title').textContent = 'SSH 部署执行报告';
        $('detail-modal-body').textContent = (res.steps || []).join('\n');
        openModal('detail-modal');
        refreshAll();
      } catch (e) {
        if (e.status === 409 && e.code === 'RESTART_REQUIRED') {
          const active = e.details?.active_tasks || 1;
          if (confirm(`该节点当前有 ${active} 路直播正在推流。继续重启 stream-agent 将导致短暂断流，确认强制重启部署吗？`)) {
            clearInterval(fastPoll);
            return app.deployNode(id, true);
          }
          return;
        }
        toast(`部署失败：${e.message}`, 'err');
        if (e.details?.steps) {
          $('detail-modal-title').textContent = '部署失败详情';
          $('detail-modal-body').textContent = `错误: ${e.message}\n\n` + e.details.steps.join('\n');
          openModal('detail-modal');
        }
        refreshAll();
      } finally {
        clearInterval(fastPoll);
      }
    },

    async deleteNode(id) {
      if (!confirm('确认删除该 VPS 节点？')) return;
      try {
        await api(`/api/v1/nodes/${id}`, { method: 'DELETE' });
        toast('节点已删除');
        refreshAll();
      } catch (e) {
        toast(e.message, 'err');
      }
    },

    openTaskModal(id = '') {
      $('task-form').reset();
      $('task-form-error').classList.add('hidden');
      $('task-form-warn').classList.add('hidden');
      $('file-check-result').classList.add('hidden');
      $('task-id').value = id;

      const sel = $('task-node-id');
      sel.innerHTML = state.nodes.length
        ? state.nodes.map((n) => `<option value="${n.id}">${esc(n.name)} (${esc(n.host)} · ${esc(n.status)})</option>`).join('')
        : `<option value="">请先添加 VPS 节点</option>`;

      if (id) {
        const t = state.tasks.find((x) => x.id === id);
        if (!t) return;
        $('task-modal-title').textContent = '编辑推流任务';
        $('task-name').value = t.name;
        $('task-node-id').value = t.node_id;
        $('task-source-type').value = t.source_type;
        $('task-source-path').value = t.source_path;
        $('task-rtmp-url').value = t.rtmp_url;
        $('task-loop').checked = !!t.loop_enabled;
        $('task-copy').checked = !!t.copy_codec;
        $('task-read-native').checked = !!t.read_native_rate;
        $('task-auto-recover').checked = !!t.auto_recover;
        $('task-extra-args').value = (t.extra_args || []).join(' ');
        $('task-douyin-quality').value = t.douyin_quality || 'ORIGIN';
        $('task-douyin-offline').value = t.douyin_offline_action || 'stop';
        $('task-douyin-fallback-video').value = t.douyin_fallback_video || '';
        $('task-douyin-record').checked = t.douyin_record_enabled !== false;
        $('task-douyin-switch-back').checked = t.douyin_auto_switch_back !== false;
        $('task-key-hint').textContent = t.has_stream_key ? `（留空保持当前 ${t.stream_key_masked} 不变）` : '（尚未设置推流码，启动前请填写）';
      } else {
        $('task-modal-title').textContent = '新建推流任务';
        $('task-rtmp-url').value = 'rtmp://a.rtmp.youtube.com/live2';
        $('task-loop').checked = true;
        $('task-copy').checked = true;
        $('task-read-native').checked = true;
        $('task-auto-recover').checked = true;
        $('task-douyin-quality').value = 'ORIGIN';
        $('task-douyin-offline').value = 'stop';
        $('task-douyin-fallback-video').value = '';
        $('task-douyin-record').checked = true;
        $('task-douyin-switch-back').checked = true;
        $('task-key-hint').textContent = '（可先留空占位，开始推流前填写）';
      }
      syncTaskSourceUI();
      loadTaskVideoPicker($('task-node-id').value);
      openModal('task-modal');
    },

    createTaskFromVideo(name, fullPath) {
      app.openTaskModal('');
      $('task-node-id').value = state.selectedVideoNode;
      $('task-name').value = name.replace(/\.[^.]+$/, '');
      $('task-source-type').value = 'local_file';
      $('task-source-path').value = fullPath;
      syncTaskSourceUI();
      loadTaskVideoPicker(state.selectedVideoNode);
    },

    async checkVideoCodec(fullPath) {
      const nodeID = state.selectedVideoNode;
      if (!nodeID) return;
      toast('正在调用远端 ffmpeg 检测编码兼容性...');
      try {
        const r = await api(`/api/v1/nodes/${nodeID}/check-file`, {
          method: 'POST',
          body: JSON.stringify({ path: fullPath }),
        });
        const lines = [
          `文件：${fullPath}`,
          `状态：${r.exists && r.readable ? '可读' : (r.error || '不可用')}`,
          `大小：${fmtBytes(r.size_bytes)}`,
          `视频编码：${r.video_codec || '未识别'}`,
          `音频编码：${r.audio_codec || '未识别'}`,
        ];
        if (r.warnings && r.warnings.length) {
          lines.push('', '兼容性提醒：', ...r.warnings.map((w) => '⚠ ' + w));
        } else if (r.exists && r.readable) {
          lines.push('', '✓ 编码兼容 YouTube RTMP，可放心使用 -c copy 零转码推流。');
        }
        $('detail-modal-title').textContent = '片源编码预检结果';
        $('detail-modal-body').textContent = lines.join('\n');
        openModal('detail-modal');
      } catch (e) {
        toast(`检测失败：${e.message}`, 'err');
      }
    },

    async deleteVideo(filename) {
      const nodeID = state.selectedVideoNode;
      if (!nodeID) return;
      if (!confirm(`确认从 VPS 删除视频文件 ${filename}？（若正被推流使用请先停止任务）`)) return;
      try {
        await api(`/api/v1/nodes/${nodeID}/videos/${encodeURIComponent(filename)}`, { method: 'DELETE' });
        toast(`已删除 ${filename}`);
        refreshVideos();
      } catch (e) {
        toast(`删除失败：${e.message}`, 'err');
      }
    },

    async cancelTransfer(tid) {
      const nodeID = state.selectedVideoNode;
      if (state.activeXHRs[tid]) {
        state.activeXHRs[tid].abort();
        delete state.activeXHRs[tid];
      }
      try {
        await api(`/api/v1/nodes/${nodeID}/videos/transfers/${encodeURIComponent(tid)}/cancel`, { method: 'POST' });
        toast('已取消传输');
      } catch {}
      refreshVideos(true);
    },

    async startTask(id) {
      try {
        await api(`/api/v1/tasks/${id}/start`, { method: 'POST' });
        toast('已下发启动推流指令');
        refreshAll();
      } catch (e) {
        toast(`启动失败：${e.message}`, 'err');
        refreshAll();
      }
    },

    async stopTask(id) {
      try {
        await api(`/api/v1/tasks/${id}/stop`, { method: 'POST' });
        toast('已停止推流');
        refreshAll();
      } catch (e) {
        toast(`停止失败：${e.message}`, 'err');
      }
    },

    async deleteTask(id, isRunning) {
      let url = `/api/v1/tasks/${id}`;
      if (isRunning) {
        if (!confirm('该任务正在推流中，确认强制停止并删除吗？')) return;
        url += '?force=true';
      } else {
        if (!confirm('确认删除该推流任务？')) return;
      }
      try {
        await api(url, { method: 'DELETE' });
        toast('任务已删除');
        refreshAll();
      } catch (e) {
        toast(e.message, 'err');
      }
    },

    showTaskLog(id) {
      const t = state.tasks.find((x) => x.id === id);
      if (!t) return;
      $('detail-modal-title').textContent = `任务异常日志 · ${t.name}`;
      $('detail-modal-body').textContent = `最近错误：\n${t.last_error || '-'}\n\n最近 FFmpeg 输出（脱敏）：\n${t.recent_logs || '暂无'}`;
      openModal('detail-modal');
    },
  };
  window.app = app;

  // 事件绑定
  document.querySelectorAll('.tab').forEach((btn) => {
    btn.addEventListener('click', () => {
      document.querySelectorAll('.tab').forEach((b) => b.classList.remove('active'));
      btn.classList.add('active');
      state.activeTab = btn.dataset.tab;
      ['tasks', 'videos', 'nodes', 'events'].forEach((t) => {
        $(`tab-${t}`).classList.toggle('hidden', t !== state.activeTab);
      });
      if (state.activeTab === 'events') refreshEvents();
      if (state.activeTab === 'videos') {
        syncVideoNodeSelector();
        refreshVideos();
      }
    });
  });

  // 视频素材相关事件绑定
  $('video-node-select').addEventListener('change', () => {
    state.selectedVideoNode = $('video-node-select').value;
    refreshVideos();
  });
  $('btn-refresh-videos').addEventListener('click', () => refreshVideos());

  const dropzone = $('video-dropzone');
  const fileInput = $('video-file-input');
  function handlePickedFile(file) {
    if (!file) return;
    $('video-dropzone-text').textContent = `已选择：${file.name} (${fmtBytes(file.size)})`;
    $('video-upload-name').value = file.name;
  }
  fileInput.addEventListener('change', () => handlePickedFile(fileInput.files[0]));
  dropzone.addEventListener('dragover', (e) => { e.preventDefault(); dropzone.classList.add('dragover'); });
  dropzone.addEventListener('dragleave', () => dropzone.classList.remove('dragover'));
  dropzone.addEventListener('drop', (e) => {
    e.preventDefault();
    dropzone.classList.remove('dragover');
    if (e.dataTransfer.files && e.dataTransfer.files[0]) {
      fileInput.files = e.dataTransfer.files;
      handlePickedFile(e.dataTransfer.files[0]);
    }
  });

  $('btn-start-upload').addEventListener('click', () => {
    const nodeID = $('video-node-select').value;
    const file = fileInput.files && fileInput.files[0];
    const filename = ($('video-upload-name').value || '').trim();
    if (!nodeID) return toast('请先选择目标 VPS 节点', 'err');
    if (!file) return toast('请先选择要上传的视频文件', 'err');
    if (!filename) return toast('请填写保存文件名', 'err');

    const transferID = 'up-' + Date.now() + '-' + Math.random().toString(36).slice(2, 8);
    const url = `/api/v1/nodes/${encodeURIComponent(nodeID)}/videos/upload?filename=${encodeURIComponent(filename)}&transfer_id=${encodeURIComponent(transferID)}`;

    const xhr = new XMLHttpRequest();
    state.activeXHRs[transferID] = xhr;
    xhr.open('PUT', url, true);
    xhr.withCredentials = true;

    // 立即插入一条初始传输进度项，并启动高频轮询读取后端真实写入 VPS 的进度。
    state.transfers.unshift({
      id: transferID,
      node_id: nodeID,
      filename,
      kind: 'upload',
      status: 'running',
      transferred_bytes: 0,
      total_bytes: file.size,
      percent: 0,
      speed_mb_per_sec: 0,
    });
    renderTransfers();
    updateVideoFastPoller();

    xhr.onload = () => {
      delete state.activeXHRs[transferID];
      if (xhr.status >= 200 && xhr.status < 300) {
        toast(`上传完成：${filename}`);
        fileInput.value = '';
        $('video-upload-name').value = '';
        $('video-dropzone-text').textContent = '点击选择或拖拽视频文件到此处';
      } else {
        let msg = `HTTP ${xhr.status}`;
        try { msg = JSON.parse(xhr.responseText)?.error || msg; } catch {}
        toast(`上传失败：${msg}`, 'err');
      }
      refreshVideos(true);
    };
    xhr.onerror = () => {
      delete state.activeXHRs[transferID];
      toast('上传连接中断', 'err');
      refreshVideos(true);
    };
    xhr.onabort = () => {
      delete state.activeXHRs[transferID];
      refreshVideos(true);
    };

    xhr.send(file);
  });

  $('btn-start-download').addEventListener('click', async () => {
    const nodeID = $('video-node-select').value;
    const rawURL = $('video-dl-url').value.trim();
    const filename = $('video-dl-name').value.trim();
    if (!nodeID) return toast('请先选择目标 VPS 节点', 'err');
    if (!rawURL) return toast('请填写视频直链 URL', 'err');
    try {
      const tr = await api(`/api/v1/nodes/${nodeID}/videos/download`, {
        method: 'POST',
        body: JSON.stringify({ url: rawURL, filename }),
      });
      toast(`已下发 VPS 下载任务：${tr.filename}`);
      $('video-dl-url').value = '';
      $('video-dl-name').value = '';
      state.transfers.unshift(tr);
      renderTransfers();
      updateVideoFastPoller();
    } catch (e) {
      toast(`下发下载失败：${e.message}`, 'err');
    }
  });

  $('task-node-id').addEventListener('change', () => loadTaskVideoPicker($('task-node-id').value));
  $('btn-reload-picker').addEventListener('click', () => loadTaskVideoPicker($('task-node-id').value));
  $('btn-reload-fallback-picker').addEventListener('click', () => loadTaskVideoPicker($('task-node-id').value));
  $('task-video-picker').addEventListener('change', () => {
    const v = $('task-video-picker').value;
    if (v) $('task-source-path').value = v;
  });
  $('task-fallback-picker').addEventListener('change', () => {
    const v = $('task-fallback-picker').value;
    if (v) $('task-douyin-fallback-video').value = v;
  });
  $('task-douyin-offline').addEventListener('change', syncDouyinOfflineUI);

  // 抖音全局设置弹窗
  $('btn-douyin-settings').addEventListener('click', async () => {
    $('douyin-settings-error').classList.add('hidden');
    $('douyin-cookie-input').value = '';
    $('douyin-cookie-clear').checked = false;
    try {
      const cfg = await api('/api/v1/settings/douyin');
      $('douyin-check-interval').value = cfg.check_interval_sec || 60;
      $('douyin-cookie-hint').textContent = cfg.has_cookie
        ? `（当前已保存 ${cfg.cookie_masked}）`
        : '（当前未配置）';
      openModal('douyin-settings-modal');
    } catch (e) {
      toast(`加载抖音设置失败：${e.message}`, 'err');
    }
  });

  $('douyin-settings-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    $('douyin-settings-error').classList.add('hidden');
    try {
      await api('/api/v1/settings/douyin', {
        method: 'PUT',
        body: JSON.stringify({
          cookie: $('douyin-cookie-input').value.trim(),
          clear_cookie: $('douyin-cookie-clear').checked,
          check_interval_sec: parseInt($('douyin-check-interval').value, 10) || 60,
        }),
      });
      toast('抖音全局设置已保存');
      closeModal('douyin-settings-modal');
    } catch (err) {
      $('douyin-settings-error').textContent = err.message;
      $('douyin-settings-error').classList.remove('hidden');
    }
  });

  // VPS 端实时检测抖音直播间
  $('btn-probe-douyin').addEventListener('click', async () => {
    const nodeID = $('task-node-id').value;
    const roomURL = $('task-source-path').value.trim();
    const quality = $('task-douyin-quality').value;
    const box = $('file-check-result');
    if (!nodeID || !roomURL) {
      box.textContent = '请先选择目标 VPS 并填写抖音直播间链接';
      box.classList.remove('hidden');
      return;
    }
    box.textContent = '正在由目标 VPS 探测抖音直播间...';
    box.classList.remove('hidden');
    try {
      const r = await api(`/api/v1/nodes/${nodeID}/douyin/probe`, {
        method: 'POST',
        body: JSON.stringify({ url: roomURL, quality }),
      });
      if (r.error) {
        const hint = r.rate_limited ? '（建议点击顶部“抖音设置”配置 Cookie）' : '';
        box.innerHTML = `<span class="text-red">探测失败：${esc(r.error)}${hint}</span>`;
        return;
      }
      if (r.anchor_name && !$('task-name').value.trim()) {
        $('task-name').value = `抖音转播 - ${r.anchor_name}`;
      }
      if (r.is_live) {
        box.innerHTML = `<span class="text-green">✓ 正在直播 · 主播：${esc(r.anchor_name || '-')} · 标题：${esc(r.room_title || '-')} · 流：${esc((r.stream_type || '').toUpperCase())} (${esc(r.quality)})</span>`;
      } else {
        box.innerHTML = `<span class="text-amber">● 当前未开播 · 主播：${esc(r.anchor_name || '-')} · 房间号：${esc(r.room_id)}</span>`;
      }
    } catch (err) {
      box.innerHTML = `<span class="text-red">VPS 探测异常：${esc(err.message)}（请确认该节点已重新部署最新版 stream-agent）</span>`;
    }
  });

  document.querySelectorAll('[data-close-modal]').forEach((btn) => {
    btn.addEventListener('click', () => closeModal(btn.dataset.closeModal));
  });

  $('login-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    $('login-error').classList.add('hidden');
    try {
      const res = await api('/api/v1/auth/login', {
        method: 'POST',
        body: JSON.stringify({ password: $('login-password').value }),
      });
      $('login-password').value = '';
      showApp(res.version);
    } catch (err) {
      $('login-error').textContent = err.message;
      $('login-error').classList.remove('hidden');
    }
  });

  $('logout-btn').addEventListener('click', async () => {
    try { await api('/api/v1/auth/logout', { method: 'POST' }); } catch {}
    showLogin();
  });

  $('refresh-btn').addEventListener('click', refreshAll);
  $('auto-refresh-toggle').addEventListener('change', startAutoRefresh);
  $('event-filter').addEventListener('change', refreshEvents);
  $('btn-new-node').addEventListener('click', () => app.openNodeModal());
  $('btn-new-task').addEventListener('click', () => app.openTaskModal());
  $('node-auth-type').addEventListener('change', toggleAuthFields);
  $('task-source-type').addEventListener('change', syncTaskSourceUI);

  $('btn-check-file').addEventListener('click', async () => {
    const nodeID = $('task-node-id').value;
    const path = $('task-source-path').value.trim();
    const box = $('file-check-result');
    if (!nodeID || !path) {
      box.textContent = '请先选择目标 VPS 并填写文件路径';
      box.classList.remove('hidden');
      return;
    }
    box.textContent = '正在通过 SSH 隧道检测远端文件...';
    box.classList.remove('hidden');
    try {
      const r = await api(`/api/v1/nodes/${nodeID}/check-file`, {
        method: 'POST',
        body: JSON.stringify({ path }),
      });
      if (!r.exists || !r.readable) {
        box.innerHTML = `<span class="text-red">文件不可用：${esc(r.error || '不存在或不可读')}</span>`;
        return;
      }
      const mb = (r.size_bytes / 1024 / 1024).toFixed(2);
      const codecs = [r.video_codec && `视频: ${r.video_codec}`, r.audio_codec && `音频: ${r.audio_codec}`].filter(Boolean).join(' · ');
      const warns = (r.warnings || []).map((w) => `<div class="text-amber">⚠ ${esc(w)}</div>`).join('');
      box.innerHTML = `<span class="text-green">✓ 文件可读（${mb} MB）${codecs ? ' · ' + esc(codecs) : ''}</span>${warns}`;
    } catch (err) {
      box.innerHTML = `<span class="text-red">检测失败：${esc(err.message)}</span>`;
    }
  });

  $('node-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    $('node-form-error').classList.add('hidden');
    const id = $('node-id').value;
    const payload = {
      name: $('node-name').value.trim(),
      host: $('node-host').value.trim(),
      ssh_port: parseInt($('node-port').value, 10) || 22,
      ssh_user: $('node-user').value.trim() || 'root',
      auth_type: $('node-auth-type').value,
      ssh_password: $('node-password').value,
      ssh_private_key: $('node-private-key').value,
      agent_listen_addr: $('node-listen-addr').value.trim() || '127.0.0.1:18080',
      tags: $('node-tags').value.split(',').map((s) => s.trim()).filter(Boolean),
      note: $('node-note').value.trim(),
    };
    try {
      if (id) {
        await api(`/api/v1/nodes/${id}`, { method: 'PUT', body: JSON.stringify(payload) });
        toast('节点已更新');
      } else {
        await api('/api/v1/nodes', { method: 'POST', body: JSON.stringify(payload) });
        toast('节点已添加，点击“部署”即可自动安装 stream-agent');
      }
      closeModal('node-modal');
      refreshAll();
    } catch (err) {
      $('node-form-error').textContent = err.message;
      $('node-form-error').classList.remove('hidden');
    }
  });

  $('task-form').addEventListener('submit', async (e) => {
    e.preventDefault();
    $('task-form-error').classList.add('hidden');
    $('task-form-warn').classList.add('hidden');
    const id = $('task-id').value;
    const extraRaw = $('task-extra-args').value.trim();
    const payload = {
      name: $('task-name').value.trim(),
      node_id: $('task-node-id').value,
      source_type: $('task-source-type').value,
      source_path: $('task-source-path').value.trim(),
      rtmp_url: $('task-rtmp-url').value.trim(),
      stream_key: $('task-stream-key').value.trim(),
      loop_enabled: $('task-loop').checked,
      copy_codec: $('task-copy').checked,
      read_native_rate: $('task-read-native').checked,
      auto_recover: $('task-auto-recover').checked,
      extra_args: extraRaw ? extraRaw.split(/\s+/) : [],
      douyin_quality: $('task-douyin-quality').value,
      douyin_record_enabled: $('task-douyin-record').checked,
      douyin_offline_action: $('task-douyin-offline').value,
      douyin_fallback_video: $('task-douyin-fallback-video').value.trim(),
      douyin_auto_switch_back: $('task-douyin-switch-back').checked,
    };
    try {
      const res = id
        ? await api(`/api/v1/tasks/${id}`, { method: 'PUT', body: JSON.stringify(payload) })
        : await api('/api/v1/tasks', { method: 'POST', body: JSON.stringify(payload) });
      if (res.duplicate_warnings && res.duplicate_warnings.length > 0) {
        toast(`保存成功（提示：${res.duplicate_warnings[0]}）`, 'ok');
      } else {
        toast(id ? '任务已更新' : '任务已创建');
      }
      closeModal('task-modal');
      refreshAll();
    } catch (err) {
      $('task-form-error').textContent = err.message;
      $('task-form-error').classList.remove('hidden');
    }
  });

  // 初始化登录态检查
  api('/api/v1/auth/me')
    .then((me) => showApp(me.version))
    .catch(() => showLogin());
})();

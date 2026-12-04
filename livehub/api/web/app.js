(() => {
  const state = {
    activeTab: 'tasks',
    taskFilter: 'all',
    taskQuery: '',
    nodes: [],
    tasks: [],
    events: [],
    videos: [],
    videoDisk: null,
    transfers: [],
    selectedVideoNode: '',
    revealedKeys: {},
    activeXHRs: {},
    previewTarget: null,
    videoPollTimer: null,
    timer: null,
  };

  const $ = (id) => document.getElementById(id);

  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function toast(msg, type = 'ok') {
    const el = document.createElement('div');
    const toneClass = type === 'err'
      ? 'border-red-200 bg-white text-red-700'
      : 'border-neutral-200 bg-white text-neutral-900';
    const dotClass = type === 'err' ? 'bg-red-500' : 'bg-emerald-500';
    el.className = `animate-toast pointer-events-auto flex max-w-sm items-center gap-2.5 rounded-xl border px-4 py-2.5 text-xs font-medium shadow-[0_8px_24px_-6px_rgba(0,0,0,0.12)] ${toneClass}`;
    el.innerHTML = `<span class="h-2 w-2 shrink-0 rounded-full ${dotClass}"></span><span>${esc(msg)}</span>`;
    $('toast-root').appendChild(el);
    setTimeout(() => {
      el.style.opacity = '0';
      el.style.transition = 'opacity 180ms ease';
      setTimeout(() => el.remove(), 200);
    }, 3600);
  }

  // 原生 <dialog> 开关与 Safari closedby="any" 轻关闭兜底
  function openDialog(id) {
    const dlg = $(id);
    if (!dlg) return;
    if (!dlg.open) dlg.showModal();
  }

  function closeDialog(id) {
    const dlg = $(id);
    if (!dlg) return;
    if (dlg.open) dlg.close();
  }

  function installLightDismissFallback() {
    if ('closedBy' in HTMLDialogElement.prototype) return;
    const isOutside = (e, dialog) => {
      const r = dialog.getBoundingClientRect();
      return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
    };
    document.querySelectorAll('dialog[closedby="any"]').forEach((dialog) => {
      let pressedOutside = false;
      dialog.addEventListener('pointerdown', (e) => {
        pressedOutside = isOutside(e, dialog);
      });
      dialog.addEventListener('pointerup', (e) => {
        if (pressedOutside && isOutside(e, dialog)) dialog.close();
      });
    });
  }

  // 自定义 Vercel 风格异步确认弹窗（完全替代 window.confirm）
  function askConfirm({ title, message, confirmText = '确认', tone = 'danger' }) {
    return new Promise((resolve) => {
      const dlg = $('confirm-dialog');
      $('confirm-title').textContent = title;
      $('confirm-message').textContent = message;
      const okBtn = $('confirm-ok-btn');
      const iconWrap = $('confirm-icon-wrap');
      okBtn.textContent = confirmText;

      if (tone === 'warn') {
        okBtn.className = 'rounded-lg bg-amber-600 px-4 py-2 text-xs font-medium text-white shadow-xs transition hover:bg-amber-700';
        iconWrap.className = 'flex h-9 w-9 shrink-0 items-center justify-center rounded-full border border-amber-200 bg-amber-50 text-amber-600';
      } else if (tone === 'primary') {
        okBtn.className = 'rounded-lg bg-neutral-900 px-4 py-2 text-xs font-medium text-white shadow-xs transition hover:bg-neutral-800';
        iconWrap.className = 'flex h-9 w-9 shrink-0 items-center justify-center rounded-full border border-neutral-200 bg-neutral-100 text-neutral-700';
      } else {
        okBtn.className = 'rounded-lg bg-red-600 px-4 py-2 text-xs font-medium text-white shadow-xs transition hover:bg-red-700';
        iconWrap.className = 'flex h-9 w-9 shrink-0 items-center justify-center rounded-full border border-red-200 bg-red-50 text-red-600';
      }

      const onClose = () => {
        const accepted = dlg.returnValue === 'confirm';
        dlg.returnValue = '';
        resolve(accepted);
      };
      dlg.addEventListener('close', onClose, { once: true });
      dlg.returnValue = '';
      dlg.showModal();
    });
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
    /* 本地免密模式已注释 401 跳登录拦截
    if (res.status === 401 && path !== '/api/v1/auth/login') {
      showLogin();
      throw new Error('请重新登录');
    }
    */
    if (!res.ok) {
      const err = new Error(data?.error || `HTTP ${res.status}`);
      err.status = res.status;
      err.code = data?.code || '';
      err.details = data?.details;
      throw err;
    }
    return data;
  }

  /* 本地免密模式已注释登录页切换
  function showLogin() {
    stopAutoRefresh();
    $('app-view').classList.add('hidden');
    $('app-view').classList.remove('flex');
    $('login-view').classList.remove('hidden');
    $('login-password').focus();
  }
  */

  function showApp(version) {
    const loginView = $('login-view');
    if (loginView) loginView.classList.add('hidden');
    $('app-view').classList.remove('hidden');
    $('app-view').classList.add('flex');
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

  function switchTab(tab) {
    state.activeTab = tab;
    document.querySelectorAll('.nav-tab').forEach((b) => {
      const active = b.dataset.tab === tab;
      b.setAttribute('aria-selected', active ? 'true' : 'false');
      if (active) {
        b.className = 'nav-tab border-b-2 border-neutral-900 pb-2.5 pt-1 text-sm font-medium text-neutral-900 transition whitespace-nowrap';
      } else {
        b.className = 'nav-tab border-b-2 border-transparent pb-2.5 pt-1 text-sm font-medium text-neutral-500 transition hover:text-neutral-900 whitespace-nowrap';
      }
    });
    ['tasks', 'videos', 'nodes', 'events'].forEach((t) => {
      $(`tab-${t}`).classList.toggle('hidden', t !== tab);
    });
    if (tab === 'events') refreshEvents();
    if (tab === 'videos') {
      syncVideoNodeSelector();
      refreshVideos();
    }
  }

  function statusBadge(s) {
    const map = {
      online: ['border-emerald-200 bg-emerald-50 text-emerald-700', 'bg-emerald-500', '在线', false],
      streaming: ['border-emerald-200 bg-emerald-50 text-emerald-700', 'bg-emerald-500', '推流中', true],
      fallback: ['border-sky-200 bg-sky-50 text-sky-700', 'bg-sky-500', '视频垫播', true],
      starting: ['border-blue-200 bg-blue-50 text-blue-700', 'bg-blue-500', '启动中', true],
      deploying: ['border-blue-200 bg-blue-50 text-blue-700', 'bg-blue-500', '部署中', true],
      stopping: ['border-neutral-200 bg-neutral-100 text-neutral-700', 'bg-neutral-500', '停止中', false],
      reconnecting: ['border-amber-200 bg-amber-50 text-amber-800', 'bg-amber-500', '重连中', true],
      waiting: ['border-violet-200 bg-violet-50 text-violet-700', 'bg-violet-500', '等待/冷却', false],
      offline: ['border-red-200 bg-red-50 text-red-700', 'bg-red-500', '离线', false],
      deploy_failed: ['border-red-200 bg-red-50 text-red-700', 'bg-red-500', '部署失败', false],
      error: ['border-red-200 bg-red-50 text-red-700', 'bg-red-500', '错误', false],
      completed: ['border-neutral-200 bg-neutral-100 text-neutral-700', 'bg-neutral-500', '已完成', false],
      idle: ['border-neutral-200 bg-white text-neutral-600', 'bg-neutral-300', '待开播', false],
      pending: ['border-neutral-200 bg-neutral-100/80 text-neutral-600', 'bg-neutral-400', '未部署', false],
    };
    const [cls, dotCls, label, pulse] = map[s] || ['border-neutral-200 bg-neutral-100 text-neutral-600', 'bg-neutral-400', s || '-', false];
    return `<span class="inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs font-medium whitespace-nowrap ${cls}"><span class="h-1.5 w-1.5 rounded-full ${dotCls} ${pulse ? 'dot-pulse' : ''}"></span>${esc(label)}</span>`;
  }

  function sourceTag(st) {
    const labels = {
      local_file: ['border-neutral-200 bg-neutral-50 text-neutral-600', '本地视频'],
      douyin: ['border-neutral-900/15 bg-neutral-900 text-white', '抖音转播'],
      playlist: ['border-neutral-200 bg-neutral-50 text-neutral-600', '播放列表'],
      remote_url: ['border-neutral-200 bg-neutral-50 text-neutral-600', '远程流'],
    };
    const [cls, text] = labels[st] || ['border-neutral-200 bg-neutral-50 text-neutral-600', st || '-'];
    return `<span class="inline-flex items-center rounded-md border px-1.5 py-0.5 text-[11px] font-medium ${cls}">${esc(text)}</span>`;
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

  function fmtBytes(b) {
    if (!b || b <= 0) return '0 B';
    if (b >= 1024 * 1024 * 1024) return (b / (1024 * 1024 * 1024)).toFixed(2) + ' GB';
    if (b >= 1024 * 1024) return (b / (1024 * 1024)).toFixed(1) + ' MB';
    if (b >= 1024) return (b / 1024).toFixed(1) + ' KB';
    return `${b} B`;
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

    const dotNodes = $('dot-nodes');
    if (dotNodes) {
      dotNodes.className = ov.online_nodes > 0
        ? 'h-2 w-2 rounded-full bg-emerald-500'
        : 'h-2 w-2 rounded-full bg-neutral-300';
    }

    const banner = $('missing-bin-banner');
    if (ov.missing_binaries && ov.missing_binaries.length > 0) {
      banner.classList.remove('hidden');
      banner.innerHTML = `<strong class="font-semibold">待部署二进制未就绪：</strong>缺少 <code class="rounded bg-amber-100 px-1 py-0.5 font-mono text-xs">${ov.missing_binaries.map(esc).join('、')}</code>。请先运行 <code class="rounded bg-amber-100 px-1 py-0.5 font-mono text-xs">make build-agent</code> 生成 <code>stream-agent</code>（ffmpeg 将在部署时由 VPS 直接高速下载）。`;
    } else {
      banner.classList.add('hidden');
    }
  }

  function renderNodes() {
    const tb = $('nodes-tbody');
    if (!state.nodes.length) {
      tb.innerHTML = `
        <tr>
          <td colspan="7" class="px-6 py-14 text-center">
            <div class="mx-auto max-w-sm space-y-2">
              <div class="text-sm font-medium text-neutral-900">还没有纳管任何 VPS 节点</div>
              <p class="text-xs text-neutral-500">添加一台 linux/amd64 服务器后，可一键自动安装 stream-agent 与最新版 FFmpeg。</p>
              <div class="pt-2">
                <button type="button" onclick="app.openNodeModal()" class="rounded-lg bg-neutral-900 px-3.5 py-2 text-xs font-medium text-white hover:bg-neutral-800">+ 添加第一台 VPS</button>
              </div>
            </div>
          </td>
        </tr>`;
      return;
    }

    tb.innerHTML = state.nodes.map((n) => {
      const m = n.metrics;
      const metricsCell = m
        ? `
          <div class="space-y-1.5 min-w-[160px]">
            <div class="flex items-center justify-between text-[11px] text-neutral-600 font-mono">
              <span>MEM ${m.mem_used_mb}/${m.mem_total_mb}M</span>
              <span>${m.mem_percent}%</span>
            </div>
            <div class="h-1.5 w-full overflow-hidden rounded-full bg-neutral-100">
              <div class="h-full rounded-full ${m.mem_percent > 85 ? 'bg-red-500' : 'bg-neutral-800'}" style="width:${Math.min(100, m.mem_percent || 0)}%"></div>
            </div>
            <div class="flex items-center justify-between text-[11px] text-neutral-500 font-mono">
              <span>CPU ${m.cpu_percent}%</span>
              <span>任务 ${n.active_tasks}</span>
            </div>
          </div>`
        : `<span class="font-mono text-xs text-neutral-400">活跃任务 ${n.active_tasks}</span>`;

      const tags = (n.tags || []).map((t) => `<span class="rounded border border-neutral-200 bg-neutral-50 px-1.5 py-0.5 text-[11px] text-neutral-600">${esc(t)}</span>`).join(' ');

      const deployCell = n.deploy_progress
        ? `<div class="max-w-[240px] rounded-md border border-blue-200 bg-blue-50 px-2.5 py-1.5 font-mono text-[11px] text-blue-700">${esc(n.deploy_progress)}</div>`
        : (n.last_deploy_error
          ? `<button type="button" onclick="app.showTextDetail('部署错误 · ${esc(n.name)}', '${esc(n.last_deploy_error)}')" class="max-w-[220px] truncate text-left text-xs text-red-600 hover:underline" title="${esc(n.last_deploy_error)}">${esc(n.last_deploy_error)}</button>`
          : `<span class="font-mono text-xs text-neutral-500">${n.last_deploy_at ? fmtTime(n.last_deploy_at) : '-'}</span>`);

      const remoteShort = n.agent_sha256 ? n.agent_sha256.slice(0, 8) : '';
      const latestShort = n.latest_agent_sha256 ? n.latest_agent_sha256.slice(0, 8) : '';
      const curVer = n.agent_version || '-';
      const latestVer = n.latest_agent_version || '';
      const versionTitle = [
        n.update_available && latestVer ? `当前运行 ${curVer}，本地待部署 ${latestVer}` : '',
        remoteShort ? `远端 SHA-256: ${remoteShort}${latestShort ? ' / 本地: ' + latestShort : ''}` : '',
      ].filter(Boolean).join(' · ');

      let versionCell;
      if (n.update_available && latestVer && latestVer !== curVer) {
        versionCell = `
          <div class="inline-flex flex-wrap items-center gap-1" title="${esc(versionTitle)}">
            <span class="font-mono text-xs text-neutral-500">${esc(curVer)}</span>
            <span class="text-xs font-medium text-amber-600">→</span>
            <span class="inline-flex items-center rounded-full border border-amber-200 bg-amber-50 px-2 py-0.5 font-mono text-[11px] font-medium text-amber-800">${esc(latestVer)}</span>
          </div>`;
      } else if (n.update_available) {
        versionCell = `
          <div class="inline-flex flex-wrap items-center gap-1.5" title="${esc(versionTitle)}">
            <span class="font-mono text-xs font-medium text-neutral-800">${esc(curVer)}</span>
            <span class="inline-flex items-center rounded-full border border-amber-200 bg-amber-50 px-2 py-0.5 text-[11px] font-medium text-amber-800">新构建</span>
          </div>`;
      } else {
        versionCell = `
          <div class="flex flex-wrap items-center gap-1.5" title="${esc(versionTitle)}">
            <span class="font-mono text-xs font-medium text-neutral-800">${esc(curVer)}</span>
          </div>`;
      }

      const deployBtn = n.update_available
        ? `<button type="button" class="shrink-0 whitespace-nowrap rounded-lg bg-neutral-900 px-2.5 py-1 text-xs font-medium text-white transition hover:bg-neutral-800" onclick="app.deployNode('${n.id}', false)">更新部署</button>`
        : (n.status === 'online'
          ? `<button type="button" class="shrink-0 whitespace-nowrap rounded-lg border border-neutral-200 bg-white px-2.5 py-1 text-xs font-medium text-neutral-700 transition hover:bg-neutral-50" onclick="app.deployNode('${n.id}', false)">重检</button>`
          : `<button type="button" class="shrink-0 whitespace-nowrap rounded-lg bg-neutral-900 px-2.5 py-1 text-xs font-medium text-white transition hover:bg-neutral-800" onclick="app.deployNode('${n.id}', false)">部署</button>`);

      return `
        <tr class="transition hover:bg-neutral-50/70">
          <td class="px-5 py-4 align-middle">
            <div class="flex flex-wrap items-center gap-1.5">
              <span class="font-medium text-neutral-900">${esc(n.name)}</span>
              ${tags}
            </div>
            ${n.note ? `<div class="mt-0.5 text-xs text-neutral-500">${esc(n.note)}</div>` : ''}
          </td>
          <td class="px-4 py-4 align-middle font-mono text-xs text-neutral-600 whitespace-nowrap">${esc(n.ssh_user)}@${esc(n.host)}:${n.ssh_port}</td>
          <td class="px-4 py-4 align-middle">${statusBadge(n.status)}</td>
          <td class="px-4 py-4 align-middle">${metricsCell}</td>
          <td class="px-4 py-4 align-middle whitespace-nowrap">
            ${versionCell}
            <div class="mt-1.5">${deployBtn}</div>
          </td>
          <td class="px-4 py-4 align-middle">${deployCell}</td>
          <td class="px-5 py-4 align-middle text-right whitespace-nowrap">
            <div class="inline-flex flex-nowrap items-center justify-end gap-1.5">
              <button type="button" class="shrink-0 whitespace-nowrap rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-700 transition hover:bg-neutral-50" onclick="app.testSSH('${n.id}')">测试</button>
              <button type="button" class="shrink-0 whitespace-nowrap rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-700 transition hover:bg-neutral-50" onclick="app.openNodeModal('${n.id}')">编辑</button>
              <button type="button" class="shrink-0 whitespace-nowrap rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-600 transition hover:bg-neutral-50" onclick="app.resetHostKey('${n.id}')">重置指纹</button>
              <button type="button" class="shrink-0 whitespace-nowrap rounded-lg border border-red-200 bg-red-50/70 px-2.5 py-1.5 text-xs font-medium text-red-600 transition hover:bg-red-100/70" onclick="app.deleteNode('${n.id}')">删除</button>
            </div>
          </td>
        </tr>
      `;
    }).join('');
  }

  function filterTasks(tasks) {
    const q = state.taskQuery.trim().toLowerCase();
    return tasks.filter((t) => {
      const isRunning = t.desired_state === 'running' || ['starting', 'streaming', 'reconnecting', 'waiting', 'fallback'].includes(t.runtime_state);
      if (state.taskFilter === 'active' && !isRunning) return false;
      if (state.taskFilter === 'error' && t.runtime_state !== 'error') return false;
      if (state.taskFilter === 'completed' && t.runtime_state !== 'completed') return false;
      if (state.taskFilter === 'idle' && (isRunning || t.runtime_state === 'error' || t.runtime_state === 'completed')) return false;
      if (!q) return true;
      const hay = `${t.name} ${t.node_name || ''} ${t.source_path} ${t.anchor_name || ''} ${t.room_title || ''}`.toLowerCase();
      return hay.includes(q);
    });
  }

  function renderTasks() {
    const tb = $('tasks-tbody');
    if (!state.tasks.length) {
      const hasNode = state.nodes.length > 0;
      tb.innerHTML = `
        <tr>
          <td colspan="8" class="px-6 py-16 text-center">
            <div class="mx-auto max-w-md space-y-2.5">
              <div class="text-sm font-semibold text-neutral-900">${hasNode ? '还没有推流任务' : '欢迎使用 yt-livehub'}</div>
              <p class="text-xs leading-relaxed text-neutral-500">
                ${hasNode
                  ? '立即创建一个 VPS 本地视频循环任务，或添加一个抖音直播转播任务（支持边推边录 1 小时与下播自动垫播）。'
                  : '第一步请先添加一台 linux/amd64 VPS 并点击一键部署，随后即可创建推流任务。'}
              </p>
              <div class="flex flex-wrap justify-center gap-2.5 pt-2">
                ${hasNode
                  ? `<button type="button" onclick="app.openTaskModal('', 'local_file')" class="rounded-lg bg-neutral-900 px-3.5 py-2 text-xs font-medium text-white hover:bg-neutral-800">+ 新建本地视频推流</button>
                     <button type="button" onclick="app.openTaskModal('', 'douyin')" class="rounded-lg border border-neutral-200 bg-white px-3.5 py-2 text-xs font-medium text-neutral-800 hover:bg-neutral-50">+ 新建抖音转播</button>`
                  : `<button type="button" onclick="app.goAddNode()" class="rounded-lg bg-neutral-900 px-3.5 py-2 text-xs font-medium text-white hover:bg-neutral-800">+ 添加 VPS 节点</button>`}
              </div>
            </div>
          </td>
        </tr>`;
      return;
    }

    const filtered = filterTasks(state.tasks);
    if (!filtered.length) {
      tb.innerHTML = `<tr><td colspan="8" class="px-6 py-12 text-center text-xs text-neutral-400">当前筛选条件下没有匹配的推流任务</td></tr>`;
      return;
    }

    tb.innerHTML = filtered.map((t) => {
      const isCompleted = t.runtime_state === 'completed';
      const isRunning = !isCompleted && (t.desired_state === 'running' || ['starting', 'streaming', 'reconnecting', 'waiting', 'fallback'].includes(t.runtime_state));

      let rate;
      const totalElapsedSec = (isRunning && t.started_at)
        ? Math.max(0, Math.floor((Date.now() - new Date(t.started_at).getTime()) / 1000))
        : (t.uptime_sec || 0);
      const uptimeDisplay = t.max_duration_sec > 0 && isRunning
        ? `${fmtUptime(totalElapsedSec)} / ${fmtMaxDuration(t.max_duration_sec)}`
        : fmtUptime(t.uptime_sec);
      if (isCompleted) {
        rate = t.ended_at
          ? `<div class="text-[11px] text-neutral-500">结束于</div><div class="text-[11px] text-neutral-400">${fmtTime(t.ended_at)}</div>`
          : `<span class="text-neutral-400">已归档</span>`;
      } else if (t.bitrate_kbps > 0) {
        rate = `<div>${t.bitrate_kbps.toFixed(0)} kbps ${t.fps ? '· ' + t.fps.toFixed(0) + 'fps' : ''}</div><div class="text-[11px] text-neutral-400">${uptimeDisplay}</div>`;
      } else {
        rate = `<span class="text-neutral-400">${(totalElapsedSec > 0 || t.uptime_sec > 0) ? uptimeDisplay : '-'}</span>`;
      }

      const revealed = state.revealedKeys[t.id];
      const eyeOpenSvg = `<svg class="h-3.5 w-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>`;
      const eyeOffSvg = `<svg class="h-3.5 w-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><path d="M9.88 9.88a3 3 0 1 0 4.24 4.24"/><path d="M10.73 5.08A10.43 10.43 0 0 1 12 5c7 0 10 7 10 7a13.16 13.16 0 0 1-1.67 2.68"/><path d="M6.61 6.61A13.526 13.526 0 0 0 2 12s3 7 10 7a9.74 9.74 0 0 0 5.39-1.61"/><line x1="2" x2="22" y1="2" y2="22"/></svg>`;
      const keyCell = t.has_stream_key
        ? `<div class="inline-flex items-center gap-1.5">
            <span class="font-mono text-xs ${revealed ? 'select-all text-neutral-900' : 'text-neutral-600'}">${esc(revealed || t.stream_key_masked)}</span>
            <button type="button" onclick="app.toggleRevealKey('${t.id}')" class="rounded p-1 text-neutral-400 transition hover:bg-neutral-100 hover:text-neutral-800" title="${revealed ? '隐藏推流码' : '显示推流码'}" aria-label="${revealed ? '隐藏推流码' : '显示推流码'}">${revealed ? eyeOffSvg : eyeOpenSvg}</button>
          </div>`
        : `<span class="inline-flex rounded-full border border-amber-200 bg-amber-50 px-2 py-0.5 text-[11px] font-medium text-amber-700">未填推流码</span>`;

      const maxDurTag = t.max_duration_sec > 0 ? `上限 ${fmtMaxDuration(t.max_duration_sec)}` : '';
      const metaLine = t.source_type === 'douyin'
        ? [
            t.anchor_name ? `主播 ${t.anchor_name}` : '',
            t.douyin_quality || 'ORIGIN',
            t.douyin_record_enabled ? '1h 录播' : '',
            t.douyin_offline_action === 'replay' ? '下播播录播' : (t.douyin_offline_action === 'video' ? '下播播指定视频' : '下播停止'),
            maxDurTag,
          ].filter(Boolean).join(' · ')
        : [
            t.copy_codec ? '-c copy' : '转码',
            t.loop_enabled ? '循环播放' : '',
            maxDurTag,
          ].filter(Boolean).join(' · ');

      const recordHint = t.latest_record_path
        ? `<div class="mt-0.5 max-w-[240px] truncate font-mono text-[11px] text-neutral-400" title="最新录播: ${esc(t.latest_record_path)}">录播: ${esc(t.latest_record_path.split('/').pop())}</div>`
        : '';

      const errHint = t.last_error
        ? `<button type="button" onclick="app.showTaskLog('${t.id}')" class="mt-1 block max-w-[240px] truncate text-left text-[11px] ${isCompleted ? 'text-neutral-500' : 'text-red-600'} hover:underline" title="${esc(t.last_error)}">${isCompleted ? '' : '⚠ '}${esc(t.last_error)}</button>`
        : '';

      const primaryBtns = isCompleted
        ? `<button type="button" class="rounded-lg bg-neutral-900 px-3 py-1.5 text-xs font-medium text-white transition hover:bg-neutral-800" onclick="app.duplicateTask('${t.id}')">复制</button>`
        : (isRunning
          ? `<button type="button" class="rounded-lg border border-red-200 bg-red-50 px-3 py-1.5 text-xs font-medium text-red-600 transition hover:bg-red-100" onclick="app.stopTask('${t.id}')">结束</button>
             <button type="button" class="rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-700 transition hover:bg-neutral-50" onclick="app.duplicateTask('${t.id}')">复制</button>
             <button type="button" class="rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-700 transition hover:bg-neutral-50" onclick="app.openTaskModal('${t.id}')">编辑</button>`
          : `<button type="button" class="rounded-lg bg-neutral-900 px-3 py-1.5 text-xs font-medium text-white transition hover:bg-neutral-800" onclick="app.startTask('${t.id}')">启动</button>
             <button type="button" class="rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-700 transition hover:bg-neutral-50" onclick="app.duplicateTask('${t.id}')">复制</button>
             <button type="button" class="rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-700 transition hover:bg-neutral-50" onclick="app.openTaskModal('${t.id}')">编辑</button>`);

      return `
        <tr class="transition hover:bg-neutral-50/70 ${isCompleted ? 'bg-neutral-50/35' : ''}">
          <td class="px-5 py-4 align-middle">
            <div class="font-medium ${isCompleted ? 'text-neutral-600' : 'text-neutral-900'}">${esc(t.name)}</div>
            <div class="mt-0.5 text-xs text-neutral-500">${esc(metaLine)}</div>
            ${recordHint}
            ${errHint}
          </td>
          <td class="px-4 py-4 align-middle text-xs font-medium text-neutral-700 whitespace-nowrap">${esc(t.node_name || t.node_id)}</td>
          <td class="px-4 py-4 align-middle">
            <div>${sourceTag(t.source_type)}</div>
            <div class="mt-1 max-w-[220px] truncate font-mono text-[11px] text-neutral-500" title="${esc(t.source_path)}">${esc(t.source_path)}</div>
          </td>
          <td class="px-4 py-4 align-middle whitespace-nowrap">${keyCell}</td>
          <td class="px-4 py-4 align-middle">${statusBadge(t.runtime_state)}</td>
          <td class="px-4 py-4 align-middle font-mono text-xs text-neutral-700 whitespace-nowrap">${rate}</td>
          <td class="px-4 py-4 align-middle font-mono text-xs text-neutral-600">${t.reconnect_count}</td>
          <td class="px-5 py-4 align-middle text-right">
            <div class="inline-flex flex-wrap justify-end gap-1.5">
              ${primaryBtns}
              <button type="button" class="rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-500 transition hover:border-red-200 hover:bg-red-50 hover:text-red-600" onclick="app.deleteTask('${t.id}', ${isRunning})">删除</button>
            </div>
          </td>
        </tr>
      `;
    }).join('');
  }

  function renderEvents() {
    const tb = $('events-tbody');
    if (!state.events.length) {
      tb.innerHTML = `<tr><td colspan="4" class="px-6 py-12 text-center text-xs text-neutral-400">暂无运维事件日志</td></tr>`;
      return;
    }
    const levelMap = {
      info: 'border-neutral-200 bg-neutral-50 text-neutral-600',
      warn: 'border-amber-200 bg-amber-50 text-amber-800',
      error: 'border-red-200 bg-red-50 text-red-700',
    };
    tb.innerHTML = state.events.map((ev) => `
      <tr class="transition hover:bg-neutral-50/70">
        <td class="px-5 py-3.5 align-top font-mono text-xs text-neutral-500 whitespace-nowrap">${fmtTime(ev.created_at)}</td>
        <td class="px-4 py-3.5 align-top">
          <span class="inline-flex rounded-full border px-2 py-0.5 text-[11px] font-medium ${levelMap[ev.level] || 'border-neutral-200 bg-neutral-50 text-neutral-600'}">${esc(ev.level)}</span>
        </td>
        <td class="px-4 py-3.5 align-top font-mono text-xs text-neutral-600 whitespace-nowrap">${esc(ev.entity_type)}/${esc(ev.event_type)}</td>
        <td class="px-5 py-3.5 align-top text-xs text-neutral-800">
          <div>${esc(ev.message)}</div>
          ${ev.detail_json ? `<div class="mt-1 max-w-xl truncate font-mono text-[11px] text-neutral-400" title="${esc(ev.detail_json)}">${esc(ev.detail_json)}</div>` : ''}
        </td>
      </tr>
    `).join('');
  }

  // 视频素材管理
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
      state.videoDisk = null;
      state.transfers = [];
      renderVideoDisk();
      renderVideos();
      renderTransfers();
      return;
    }
    state.selectedVideoNode = nodeID;
    try {
      const res = await api(`/api/v1/nodes/${nodeID}/videos`);
      state.videos = res.files || [];
      state.videoDisk = res.disk || null;
      state.transfers = res.transfers || [];
      renderVideoDisk();
      renderVideos();
      renderTransfers();
      updateVideoFastPoller();
    } catch (e) {
      if (!silent) toast(`获取视频目录失败：${e.message}`, 'err');
    }
  }

  function renderVideoDisk() {
    const bar = $('video-disk-bar');
    if (!bar) return;
    if (!state.selectedVideoNode) {
      bar.classList.add('hidden');
      return;
    }

    let disk = state.videoDisk;
    // 若 df 暂未返回，兜底使用节点心跳里的磁盘指标。
    if (!disk) {
      const node = state.nodes.find((n) => n.id === state.selectedVideoNode);
      if (node && node.metrics && node.metrics.disk_total_gb > 0) {
        const gb = 1024 * 1024 * 1024;
        const total = Math.round(node.metrics.disk_total_gb * gb);
        const used = Math.round(node.metrics.disk_used_gb * gb);
        disk = {
          total_bytes: total,
          used_bytes: used,
          avail_bytes: Math.max(0, total - used),
          used_percent: node.metrics.disk_percent || 0,
        };
      }
    }

    if (!disk || !disk.total_bytes) {
      bar.classList.add('hidden');
      return;
    }

    bar.classList.remove('hidden');
    const pct = Math.min(100, Math.max(0, disk.used_percent || 0));
    const assetsBytes = state.videos.reduce((acc, f) => acc + (f.size_bytes || 0), 0);

    $('video-disk-avail').textContent = `剩余 ${fmtBytes(disk.avail_bytes)}`;
    $('video-disk-avail').className = pct >= 85
      ? 'font-mono font-semibold text-red-600'
      : (pct >= 70 ? 'font-mono font-semibold text-amber-700' : 'font-mono font-semibold text-emerald-700');
    $('video-disk-used-total').textContent = `已用 ${fmtBytes(disk.used_bytes)} / 总计 ${fmtBytes(disk.total_bytes)}`;
    $('video-assets-total').textContent = `素材库 ${state.videos.length} 个文件 (${fmtBytes(assetsBytes)})`;
    $('video-disk-pct').textContent = `${pct.toFixed(1)}%`;

    const fill = $('video-disk-fill');
    fill.style.width = `${pct}%`;
    fill.className = pct >= 85
      ? 'h-full rounded-full bg-red-500 transition-all duration-300'
      : (pct >= 70 ? 'h-full rounded-full bg-amber-500 transition-all duration-300' : 'h-full rounded-full bg-neutral-900 transition-all duration-300');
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
      const kindLabel = tr.kind === 'upload' ? '本地直传' : 'VPS 下载';
      const statusMap = {
        running: ['border-blue-200 bg-blue-50 text-blue-700', '传输中', 'bg-neutral-900'],
        done: ['border-emerald-200 bg-emerald-50 text-emerald-700', '已完成', 'bg-emerald-500'],
        error: ['border-red-200 bg-red-50 text-red-700', '失败', 'bg-red-500'],
        canceled: ['border-neutral-200 bg-neutral-100 text-neutral-600', '已取消', 'bg-neutral-400'],
      };
      const [bCls, bLabel, barCls] = statusMap[tr.status] || ['border-neutral-200 bg-neutral-100 text-neutral-600', tr.status, 'bg-neutral-800'];
      const pct = tr.total_bytes > 0 ? Math.min(100, tr.percent || 0) : (tr.status === 'done' ? 100 : 100);
      const sizeText = tr.total_bytes > 0
        ? `${fmtBytes(tr.transferred_bytes)} / ${fmtBytes(tr.total_bytes)} (${pct.toFixed(1)}%)`
        : `${fmtBytes(tr.transferred_bytes)}`;
      const speedText = tr.status === 'running' && tr.speed_mb_per_sec > 0 ? ` · ${tr.speed_mb_per_sec.toFixed(2)} MB/s` : '';
      return `
        <div class="py-3 first:pt-0 last:pb-0">
          <div class="mb-2 flex flex-wrap items-center justify-between gap-2">
            <div class="flex items-center gap-2">
              <span class="rounded border border-neutral-200 bg-neutral-50 px-1.5 py-0.5 text-[11px] font-medium text-neutral-600">${kindLabel}</span>
              <span class="text-xs font-medium text-neutral-900">${esc(tr.filename)}</span>
              <span class="inline-flex rounded-full border px-2 py-0.5 text-[11px] font-medium ${bCls}">${bLabel}</span>
            </div>
            <div class="flex items-center gap-2.5">
              <span class="font-mono text-xs text-neutral-500">${esc(sizeText + speedText)}</span>
              ${tr.status === 'running'
                ? `<button type="button" class="rounded-md border border-red-200 bg-red-50 px-2 py-0.5 text-[11px] font-medium text-red-600 hover:bg-red-100" onclick="app.cancelTransfer('${tr.id}')">取消</button>`
                : ''}
            </div>
          </div>
          <div class="h-1.5 w-full overflow-hidden rounded-full bg-neutral-100">
            <div class="h-full rounded-full transition-all duration-300 ${barCls}" style="width:${pct}%"></div>
          </div>
          ${tr.error ? `<div class="mt-1.5 text-xs text-red-600">${esc(tr.error)}</div>` : ''}
        </div>
      `;
    }).join('');
  }

  function renderVideos() {
    const tb = $('videos-tbody');
    if (!state.selectedVideoNode) {
      tb.innerHTML = `<tr><td colspan="5" class="px-6 py-12 text-center text-xs text-neutral-400">请先添加并部署 VPS 节点</td></tr>`;
      return;
    }
    if (!state.videos.length) {
      tb.innerHTML = `<tr><td colspan="5" class="px-6 py-12 text-center text-xs text-neutral-400">该 VPS 的 /opt/yt-livehub/videos/ 目录下暂无视频，可在上方本地上传或 URL 直下</td></tr>`;
      return;
    }
    tb.innerHTML = state.videos.map((f) => {
      const canPreview = !/\.txt$/i.test(f.name || '');
      return `
      <tr class="transition hover:bg-neutral-50/70">
        <td class="px-5 py-3.5 align-middle font-medium text-neutral-900">
          <div class="max-w-[220px] truncate" title="${esc(f.name)}">${esc(f.name)}</div>
        </td>
        <td class="px-4 py-3.5 align-middle font-mono text-xs text-neutral-500">
          <div class="max-w-[240px] truncate" title="${esc(f.path)}">${esc(f.path)}</div>
        </td>
        <td class="px-4 py-3.5 align-middle font-mono text-xs text-neutral-700 whitespace-nowrap">${fmtBytes(f.size_bytes)}</td>
        <td class="px-4 py-3.5 align-middle font-mono text-xs text-neutral-500 whitespace-nowrap">${fmtTime(f.mod_time)}</td>
        <td class="px-5 py-3.5 align-middle text-right whitespace-nowrap">
          <div class="inline-flex flex-nowrap items-center justify-end gap-1.5">
            <button type="button" class="shrink-0 whitespace-nowrap rounded-lg bg-neutral-900 px-2.5 py-1.5 text-xs font-medium text-white hover:bg-neutral-800" onclick="app.createTaskFromVideo('${esc(f.name)}', '${esc(f.path)}')">去建推流</button>
            ${canPreview ? `<button type="button" class="shrink-0 whitespace-nowrap rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-700 hover:bg-neutral-50" onclick="app.previewVideo('${esc(f.name)}', ${Number(f.size_bytes) || 0})">预览</button>` : ''}
            <button type="button" class="shrink-0 whitespace-nowrap rounded-lg border border-neutral-200 bg-white px-2.5 py-1.5 text-xs font-medium text-neutral-700 hover:bg-neutral-50" onclick="app.checkVideoCodec('${esc(f.path)}')">编码检测</button>
            <button type="button" class="shrink-0 whitespace-nowrap rounded-lg border border-red-200 bg-red-50/70 px-2.5 py-1.5 text-xs font-medium text-red-600 hover:bg-red-100/70" onclick="app.deleteVideo('${esc(f.name)}')">删除</button>
          </div>
        </td>
      </tr>
    `;
    }).join('');
  }

  async function loadTaskVideoPicker(nodeID) {
    const pickers = [$('task-video-picker'), $('task-fallback-picker')].filter(Boolean);
    if (!pickers.length) return;
    if (!nodeID) {
      pickers.forEach((p) => { p.innerHTML = `<option value="">-- 请先选择目标 VPS 节点 --</option>`; });
      return;
    }
    pickers.forEach((p) => { p.innerHTML = `<option value="">正在读取该 VPS 素材库...</option>`; });
    try {
      const res = await api(`/api/v1/nodes/${nodeID}/videos`);
      const files = res.files || [];
      if (!files.length) {
        pickers.forEach((p) => { p.innerHTML = `<option value="">-- 该 VPS 素材库暂无文件，可手动填写或去“视频素材”上传 --</option>`; });
        return;
      }
      const opts = `<option value="">-- 快速选择该 VPS 素材库中的视频（${files.length} 个）--</option>` +
        files.map((f) => `<option value="${esc(f.path)}">${esc(f.name)} (${fmtBytes(f.size_bytes)})</option>`).join('');
      pickers.forEach((p) => { p.innerHTML = opts; });
    } catch {
      pickers.forEach((p) => { p.innerHTML = `<option value="">-- 暂无法读取素材库（节点未在线），可手动填写路径 --</option>`; });
    }
  }

  // 表单联动 UI
  function setNodeAuthChoice(val) {
    $('node-auth-type').value = val;
    const isPK = val === 'private_key';
    $('node-pk-field').classList.toggle('hidden', !isPK);
    $('node-pk-field').classList.toggle('block', isPK);
    document.querySelectorAll('.auth-choice-btn').forEach((btn) => {
      const active = btn.dataset.authChoice === val;
      btn.className = active
        ? 'auth-choice-btn rounded-md bg-white px-3 py-1 text-xs font-medium text-neutral-900 shadow-xs transition'
        : 'auth-choice-btn rounded-md px-3 py-1 text-xs font-medium text-neutral-500 transition hover:text-neutral-900';
    });
  }

  function fmtMaxDuration(sec) {
    const s = Math.max(0, Math.floor(Number(sec) || 0));
    if (!s) return '不限';
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    if (h > 0 && m > 0) return `${h}h${m}m`;
    if (h > 0) return `${h}h`;
    if (m > 0) return `${m}m`;
    return `${s}s`;
  }

  function syncMaxDurationUI() {
    const st = $('task-source-type').value;
    const isDouyin = st === 'douyin';
    const dyOffline = $('task-douyin-offline').value;
    const enabled = ((st === 'local_file' || st === 'playlist') && $('task-loop').checked) ||
      (isDouyin && (dyOffline === 'replay' || dyOffline === 'video'));
    const wrap = $('wrap-max-duration');
    if (wrap) wrap.classList.toggle('hidden', !enabled);
    const hint = $('task-max-duration-hint');
    if (hint) {
      hint.textContent = isDouyin
        ? '按整场直播总时长计算（从点击启动起，含抖音直播与下播循环垫播），到时自动停止下播并归档；留空或填 0 为不限。'
        : '从任务启动起累计计算，到时自动停止推流下播并归档（留空或填 0 表示不限制）。';
    }
  }

  function fillMaxDurationInputs(sec) {
    const s = Math.max(0, Math.floor(Number(sec) || 0));
    if (!s) {
      $('task-max-duration-val').value = '';
      $('task-max-duration-unit').value = 'hours';
      return;
    }
    if (s % 3600 === 0) {
      $('task-max-duration-val').value = String(s / 3600);
      $('task-max-duration-unit').value = 'hours';
    } else {
      $('task-max-duration-val').value = String(Math.max(1, Math.round(s / 60)));
      $('task-max-duration-unit').value = 'minutes';
    }
  }

  function readMaxDurationSec() {
    const wrap = $('wrap-max-duration');
    if (!wrap || wrap.classList.contains('hidden')) return 0;
    const raw = parseInt($('task-max-duration-val').value, 10);
    if (!raw || raw <= 0) return 0;
    const unit = $('task-max-duration-unit').value;
    return unit === 'minutes' ? raw * 60 : raw * 3600;
  }

  function syncDouyinOfflineUI() {
    const act = $('task-douyin-offline').value;
    $('douyin-fallback-video-wrap').classList.toggle('hidden', act !== 'video');
    syncMaxDurationUI();
  }

  function setTaskSourceType(st) {
    $('task-source-type').value = st;
    document.querySelectorAll('.source-card').forEach((card) => {
      card.classList.toggle('active', card.dataset.sourceCard === st);
    });

    const isRemote = st === 'remote_url';
    const isDouyin = st === 'douyin';
    $('wrap-loop').classList.toggle('hidden', isRemote || isDouyin);
    $('wrap-read-native').classList.toggle('hidden', isDouyin);
    $('btn-check-file').classList.toggle('hidden', isRemote || isDouyin);
    $('btn-probe-douyin').classList.toggle('hidden', !isDouyin);
    $('task-video-picker-wrap').classList.toggle('hidden', st !== 'local_file');
    $('douyin-task-options').classList.toggle('hidden', !isDouyin);

    const lbl = $('task-source-label');
    if (isDouyin) {
      lbl.innerHTML = '抖音直播间链接 / 房间号 <span class="text-red-500">*</span>';
      $('task-loop').checked = false;
      $('task-read-native').checked = false;
      $('task-source-path').placeholder = 'https://live.douyin.com/80017709309 或纯数字房间号';
      syncDouyinOfflineUI();
    } else if (isRemote) {
      lbl.innerHTML = '远程拉流 URL <span class="text-red-500">*</span>';
      $('task-loop').checked = false;
      $('task-read-native').checked = false;
      $('task-source-path').placeholder = 'https://example.com/live.m3u8 或 rtmp://...';
    } else if (st === 'playlist') {
      lbl.innerHTML = 'FFmpeg concat 播放列表路径 <span class="text-red-500">*</span>';
      $('task-source-path').placeholder = '/opt/yt-livehub/videos/playlist.txt';
    } else {
      lbl.innerHTML = 'VPS 视频文件路径 <span class="text-red-500">*</span>';
      $('task-source-path').placeholder = '/opt/yt-livehub/videos/loop.mp4';
    }
    syncMaxDurationUI();
  }

  // 全局挂载操作方法
  const app = {
    goAddNode() {
      switchTab('nodes');
      app.openNodeModal('');
    },

    showTextDetail(title, text, sub = '诊断输出与详情') {
      $('detail-modal-title').textContent = title;
      $('detail-modal-sub').textContent = sub;
      $('detail-modal-body').textContent = text;
      openDialog('detail-dialog');
    },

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
        setNodeAuthChoice(n.auth_type || 'password');
        $('node-listen-addr').value = n.agent_listen_addr || '127.0.0.1:18080';
        $('node-tags').value = (n.tags || []).join(', ');
        $('node-note').value = n.note || '';
        $('node-pw-hint').textContent = n.has_password ? '（留空保持原密码不变）' : '';
        $('node-pk-hint').textContent = n.has_private_key ? '（留空保持原私钥不变）' : '';
      } else {
        $('node-modal-title').textContent = '添加 VPS 节点';
        $('node-port').value = 22;
        $('node-user').value = 'root';
        $('node-listen-addr').value = '127.0.0.1:18080';
        setNodeAuthChoice('password');
        $('node-pw-hint').textContent = '';
        $('node-pk-hint').textContent = '';
      }
      openDialog('node-dialog');
    },

    async testSSH(id) {
      toast('正在测试 SSH 连通性...');
      try {
        const res = await api(`/api/v1/nodes/${id}/test-ssh`, { method: 'POST' });
        toast(`SSH 连接正常：${res.uname}`);
      } catch (e) {
        toast(`SSH 连接失败：${e.message}`, 'err');
      }
    },

    async resetHostKey(id) {
      const ok = await askConfirm({
        title: '重置 SSH 主机指纹',
        message: '仅当该同 IP 的 VPS 重装了系统、导致报 host key mismatch 时才需要重置。重置后下次连接将重新记录指纹。',
        confirmText: '确认重置',
        tone: 'warn',
      });
      if (!ok) return;
      try {
        await api(`/api/v1/nodes/${id}/reset-host-key`, { method: 'POST' });
        toast('已重置节点 SSH 指纹');
        refreshAll();
      } catch (e) {
        toast(e.message, 'err');
      }
    },

    async deployNode(id, forceRestart = false) {
      toast(forceRestart ? '正在强制重启并部署 stream-agent...' : '正在 SSH 自动部署，实时进度见节点行...');
      const fastPoll = setInterval(refreshAll, 1000);
      refreshAll();
      try {
        const res = await api(`/api/v1/nodes/${id}/deploy`, {
          method: 'POST',
          body: JSON.stringify({ force_restart: forceRestart }),
        });
        toast(res.skipped_restart ? '部署校验完成（无变更，零断流）' : '部署成功，节点已在线');
        app.showTextDetail('SSH 部署执行报告', (res.steps || []).join('\n'), '全步骤幂等部署结果');
        refreshAll();
      } catch (e) {
        if (e.status === 409 && e.code === 'RESTART_REQUIRED') {
          clearInterval(fastPoll);
          const active = e.details?.active_tasks || 1;
          const ok = await askConfirm({
            title: '检测到节点正在推流',
            message: `该节点当前有 ${active} 路直播正在推流。继续重启 stream-agent 将导致短暂断流，确认强制重启并完成升级吗？`,
            confirmText: '强制重启部署',
            tone: 'warn',
          });
          if (ok) return app.deployNode(id, true);
          return;
        }
        toast(`部署失败：${e.message}`, 'err');
        if (e.details?.steps) {
          app.showTextDetail('部署失败详情', `错误: ${e.message}\n\n` + e.details.steps.join('\n'), '请根据步骤输出排查');
        }
        refreshAll();
      } finally {
        clearInterval(fastPoll);
      }
    },

    async deleteNode(id) {
      const n = state.nodes.find((x) => x.id === id);
      const ok = await askConfirm({
        title: `删除节点「${n ? n.name : id}」`,
        message: '删除后该节点的 SSH 凭据与配置将从控制端移除（如节点下仍有推流任务将拒绝删除）。',
        confirmText: '确认删除',
        tone: 'danger',
      });
      if (!ok) return;
      try {
        await api(`/api/v1/nodes/${id}`, { method: 'DELETE' });
        toast('节点已删除');
        refreshAll();
      } catch (e) {
        toast(e.message, 'err');
      }
    },

    openTaskModal(id = '', defaultSourceType = 'local_file') {
      $('task-form').reset();
      $('task-form-error').classList.add('hidden');
      $('task-form-warn').classList.add('hidden');
      $('file-check-result').classList.add('hidden');
      $('task-id').value = id;
      setTaskKeyVisibility(false);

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
        fillMaxDurationInputs(t.max_duration_sec || 0);
        $('task-key-hint').textContent = t.has_stream_key ? `（留空保持 ${t.stream_key_masked} 不变）` : '（尚未填写，启动前必填）';
        setTaskSourceType(t.source_type || 'local_file');
      } else {
        $('task-modal-title').textContent = defaultSourceType === 'douyin' ? '新建抖音直播转播' : '新建推流任务';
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
        fillMaxDurationInputs(0);
        $('task-key-hint').textContent = '（可先留空占位，启动前补填）';
        const online = state.nodes.find((n) => n.status === 'online');
        if (online) sel.value = online.id;
        setTaskSourceType(defaultSourceType);
      }

      loadTaskVideoPicker($('task-node-id').value);
      openDialog('task-dialog');
    },

    duplicateTask(id) {
      const t = state.tasks.find((x) => x.id === id);
      if (!t) return;
      app.openTaskModal('', t.source_type || 'local_file');
      $('task-modal-title').textContent = '复制并新建推流任务';
      const baseName = t.name.replace(/\s*-\s*新场次$/, '');
      $('task-name').value = `${baseName} - 新场次`;
      $('task-node-id').value = t.node_id;
      $('task-source-path').value = t.source_path;
      $('task-rtmp-url').value = t.rtmp_url;
      $('task-stream-key').value = '';
      $('task-key-hint').textContent = '（已清空旧推流码，请填入新一场直播的推流码）';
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
      fillMaxDurationInputs(t.max_duration_sec || 0);
      setTaskSourceType(t.source_type || 'local_file');
      loadTaskVideoPicker(t.node_id);
    },

    async toggleRevealKey(id) {
      if (state.revealedKeys[id]) {
        delete state.revealedKeys[id];
        renderTasks();
        return;
      }
      try {
        const res = await api(`/api/v1/tasks/${id}/stream-key`);
        state.revealedKeys[id] = res.stream_key || '';
        renderTasks();
      } catch (e) {
        toast(`获取推流码失败：${e.message}`, 'err');
      }
    },

    createTaskFromVideo(name, fullPath) {
      app.openTaskModal('', 'local_file');
      $('task-node-id').value = state.selectedVideoNode;
      $('task-name').value = name.replace(/\.[^.]+$/, '');
      $('task-source-path').value = fullPath;
      loadTaskVideoPicker(state.selectedVideoNode);
    },

    async checkVideoCodec(fullPath) {
      const nodeID = state.selectedVideoNode;
      if (!nodeID) return;
      toast('正在由目标 VPS 检测视频编码...');
      try {
        const r = await api(`/api/v1/nodes/${nodeID}/check-file`, {
          method: 'POST',
          body: JSON.stringify({ path: fullPath }),
        });
        const lines = [
          `文件：${fullPath}`,
          `状态：${r.exists && r.readable ? '存在且可读' : (r.error || '不可用')}`,
          `大小：${fmtBytes(r.size_bytes)}`,
          `视频编码：${r.video_codec || '未识别'}`,
          `音频编码：${r.audio_codec || '未识别'}`,
        ];
        if (r.warnings && r.warnings.length) {
          lines.push('', '兼容性提醒：', ...r.warnings.map((w) => '⚠ ' + w));
        } else if (r.exists && r.readable) {
          lines.push('', '✓ 编码兼容 YouTube RTMP，可直接开启 -c copy 零转码推流。');
        }
        app.showTextDetail('片源编码预检结果', lines.join('\n'), '基于远端 FFmpeg 流信息解析');
      } catch (e) {
        toast(`检测失败：${e.message}`, 'err');
      }
    },

    async previewVideo(filename, sizeBytes = 0) {
      const nodeID = state.selectedVideoNode;
      if (!nodeID) return;
      state.previewTarget = { nodeID, filename, sizeBytes };
      $('video-preview-title').textContent = filename;
      openDialog('video-preview-dialog');
      await app.reloadVideoPreview(false);
    },

    async reloadVideoPreview(forceRefresh = false) {
      const target = state.previewTarget;
      if (!target) return;
      const statusEl = $('video-preview-status');
      const gridEl = $('video-preview-grid');
      const subEl = $('video-preview-sub');
      const reshuffleBtn = $('btn-preview-reshuffle');

      subEl.textContent = `${target.sizeBytes ? fmtBytes(target.sizeBytes) + ' · ' : ''}${forceRefresh ? '正在重新抽取随机截图...' : '正在加载视频截图...'}`;
      statusEl.textContent = forceRefresh ? '正在通过 SSH 调用 VPS 端 FFmpeg 重新抽取随机截图...' : '正在加载截图（首次预览将从 VPS 抽取并自动缓存）...';
      statusEl.className = 'rounded-xl border border-neutral-200 bg-neutral-50 px-4 py-10 text-center text-xs text-neutral-500';
      statusEl.classList.remove('hidden');
      gridEl.classList.add('hidden');
      gridEl.innerHTML = '';
      if (reshuffleBtn) reshuffleBtn.disabled = true;

      try {
        const qs = forceRefresh ? '?refresh=1' : '';
        const res = await api(`/api/v1/nodes/${encodeURIComponent(target.nodeID)}/videos/${encodeURIComponent(target.filename)}/thumbnails${qs}`);
        if (!state.previewTarget || state.previewTarget.filename !== target.filename) return;
        const thumbs = res.thumbnails || [];
        const durText = res.duration_sec > 0 ? `总时长 ${fmtUptime(Math.round(res.duration_sec))}` : '未知时长';
        const cacheTag = res.cached ? ' · 已缓存' : ' · 已保存缓存';
        subEl.textContent = `${durText}${target.sizeBytes ? ' · ' + fmtBytes(target.sizeBytes) : ''} · ${thumbs.length} 帧${cacheTag}`;
        statusEl.classList.add('hidden');
        gridEl.innerHTML = thumbs.map((th, idx) => `
          <div class="overflow-hidden rounded-xl border border-neutral-200/90 bg-neutral-900">
            <div class="relative aspect-video w-full bg-neutral-900">
              <img src="${th.data_url}" alt="截图 ${idx + 1}" class="h-full w-full object-contain">
              <span class="absolute right-2 bottom-2 rounded-md bg-neutral-900/80 px-2 py-0.5 font-mono text-[11px] font-medium text-white">${fmtUptime(Math.round(th.timestamp_sec || 0))}</span>
            </div>
          </div>
        `).join('');
        gridEl.classList.remove('hidden');
      } catch (e) {
        if (!state.previewTarget || state.previewTarget.filename !== target.filename) return;
        subEl.textContent = target.sizeBytes ? fmtBytes(target.sizeBytes) : '预览失败';
        statusEl.textContent = `抽取截图失败：${e.message}`;
        statusEl.className = 'rounded-xl border border-red-200 bg-red-50 px-4 py-8 text-center text-xs text-red-700';
        statusEl.classList.remove('hidden');
      } finally {
        if (reshuffleBtn) reshuffleBtn.disabled = false;
      }
    },

    async deleteVideo(filename) {
      const nodeID = state.selectedVideoNode;
      if (!nodeID) return;
      const ok = await askConfirm({
        title: `删除素材「${filename}」`,
        message: '将直接从目标 VPS 硬盘删除该视频文件以释放空间（如正被推流使用请先停止任务）。',
        confirmText: '永久删除',
        tone: 'danger',
      });
      if (!ok) return false;
      try {
        await api(`/api/v1/nodes/${nodeID}/videos/${encodeURIComponent(filename)}`, { method: 'DELETE' });
        toast(`已删除 ${filename}`);
        refreshVideos();
        return true;
      } catch (e) {
        toast(`删除失败：${e.message}`, 'err');
        return false;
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
        toast('已取消传输并清理临时文件');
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
      const t = state.tasks.find((x) => x.id === id);
      const ok = await askConfirm({
        title: isRunning ? `强制停止并删除「${t ? t.name : id}」` : `删除推流任务「${t ? t.name : id}」`,
        message: isRunning
          ? '该任务当前正在推流/守候中。确认将立即停止远端 FFmpeg 推流并永久删除此任务配置。'
          : '删除后该任务配置与加密推流码将被永久移除（不会删除 VPS 上的视频文件）。',
        confirmText: isRunning ? '停止并删除' : '确认删除',
        tone: 'danger',
      });
      if (!ok) return;
      try {
        await api(`/api/v1/tasks/${id}${isRunning ? '?force=true' : ''}`, { method: 'DELETE' });
        toast('任务已删除');
        refreshAll();
      } catch (e) {
        toast(e.message, 'err');
      }
    },

    showTaskLog(id) {
      const t = state.tasks.find((x) => x.id === id);
      if (!t) return;
      const text = `最近错误：\n${t.last_error || '-'}\n\n最近 FFmpeg 输出（已自动脱敏）：\n${t.recent_logs || '暂无'}`;
      app.showTextDetail(`运行诊断 · ${t.name}`, text, `状态: ${t.runtime_state} · 重连次数: ${t.reconnect_count}`);
    },
  };
  window.app = app;

  // 导航与基础交互事件绑定
  installLightDismissFallback();

  document.querySelectorAll('.nav-tab').forEach((btn) => {
    btn.addEventListener('click', () => switchTab(btn.dataset.tab));
  });

  document.querySelectorAll('[data-close-dialog]').forEach((btn) => {
    btn.addEventListener('click', () => closeDialog(btn.dataset.closeDialog));
  });

  document.querySelectorAll('.auth-choice-btn').forEach((btn) => {
    btn.addEventListener('click', () => setNodeAuthChoice(btn.dataset.authChoice));
  });

  document.querySelectorAll('.source-card').forEach((card) => {
    card.addEventListener('click', () => setTaskSourceType(card.dataset.sourceCard));
  });

  document.querySelectorAll('.task-filter-btn').forEach((btn) => {
    btn.addEventListener('click', () => {
      state.taskFilter = btn.dataset.filter;
      document.querySelectorAll('.task-filter-btn').forEach((b) => {
        const active = b.dataset.filter === state.taskFilter;
        b.className = active
          ? 'task-filter-btn rounded-md bg-neutral-900 px-3 py-1 text-xs font-medium text-white transition'
          : 'task-filter-btn rounded-md px-3 py-1 text-xs font-medium text-neutral-600 transition hover:text-neutral-900';
      });
      renderTasks();
    });
  });

  $('task-search').addEventListener('input', (e) => {
    state.taskQuery = e.target.value;
    renderTasks();
  });

  /* 本地免密模式已注释登录表单与退出按钮事件绑定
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
  */

  $('task-loop').addEventListener('change', syncMaxDurationUI);
  document.querySelectorAll('.max-dur-preset').forEach((btn) => {
    btn.addEventListener('click', () => {
      const h = parseInt(btn.dataset.maxDurHours, 10) || 0;
      $('task-max-duration-val').value = h > 0 ? String(h) : '';
      $('task-max-duration-unit').value = 'hours';
    });
  });

  $('btn-preview-reshuffle').addEventListener('click', () => app.reloadVideoPreview(true));
  $('btn-preview-delete').addEventListener('click', async () => {
    if (!state.previewTarget) return;
    const deleted = await app.deleteVideo(state.previewTarget.filename);
    if (deleted) {
      closeDialog('video-preview-dialog');
      state.previewTarget = null;
    }
  });

  $('refresh-btn').addEventListener('click', refreshAll);
  $('auto-refresh-toggle').addEventListener('change', startAutoRefresh);
  $('event-filter').addEventListener('change', refreshEvents);
  $('btn-new-node').addEventListener('click', () => app.openNodeModal());
  $('btn-new-task').addEventListener('click', () => app.openTaskModal('', 'local_file'));
  $('btn-new-douyin-task').addEventListener('click', () => app.openTaskModal('', 'douyin'));

  // 视频素材上传与下载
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
  dropzone.addEventListener('dragover', (e) => { e.preventDefault(); dropzone.classList.add('dropzone-active'); });
  dropzone.addEventListener('dragleave', () => dropzone.classList.remove('dropzone-active'));
  dropzone.addEventListener('drop', (e) => {
    e.preventDefault();
    dropzone.classList.remove('dropzone-active');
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

  // 任务弹窗快捷素材选择 & 探测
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
        box.innerHTML = `<span class="text-red-600">文件不可用：${esc(r.error || '不存在或不可读')}</span>`;
        return;
      }
      const codecs = [r.video_codec && `视频: ${r.video_codec}`, r.audio_codec && `音频: ${r.audio_codec}`].filter(Boolean).join(' · ');
      const warns = (r.warnings || []).map((w) => `<div class="mt-1 text-amber-700">⚠ ${esc(w)}</div>`).join('');
      box.innerHTML = `<span class="font-medium text-emerald-700">✓ 文件可读（${fmtBytes(r.size_bytes)}）${codecs ? ' · ' + esc(codecs) : ''}</span>${warns}`;
    } catch (err) {
      box.innerHTML = `<span class="text-red-600">检测失败：${esc(err.message)}</span>`;
    }
  });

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
        const hint = r.rate_limited ? '（建议点击顶部「抖音设置」配置 Cookie）' : '';
        box.innerHTML = `<span class="text-red-600">探测失败：${esc(r.error)}${hint}</span>`;
        return;
      }
      if (r.anchor_name && !$('task-name').value.trim()) {
        $('task-name').value = `抖音转播 - ${r.anchor_name}`;
      }
      if (r.is_live) {
        box.innerHTML = `<span class="font-medium text-emerald-700">✓ 正在直播 · 主播：${esc(r.anchor_name || '-')} · 标题：${esc(r.room_title || '-')} · ${esc((r.stream_type || '').toUpperCase())} (${esc(r.quality)})</span>`;
      } else {
        box.innerHTML = `<span class="font-medium text-amber-700">● 当前未开播 · 主播：${esc(r.anchor_name || '-')} · 房间号：${esc(r.room_id)}</span>`;
      }
    } catch (err) {
      box.innerHTML = `<span class="text-red-600">VPS 探测异常：${esc(err.message)}（请确认节点已部署最新版 stream-agent）</span>`;
    }
  });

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
      openDialog('douyin-settings-dialog');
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
      closeDialog('douyin-settings-dialog');
    } catch (err) {
      $('douyin-settings-error').textContent = err.message;
      $('douyin-settings-error').classList.remove('hidden');
    }
  });

  function setTaskKeyVisibility(visible) {
    const input = $('task-stream-key');
    if (!input) return;
    input.type = visible ? 'text' : 'password';
    $('icon-key-eye-open').classList.toggle('hidden', visible);
    $('icon-key-eye-off').classList.toggle('hidden', !visible);
  }

  $('btn-toggle-key-input').addEventListener('click', () => {
    const input = $('task-stream-key');
    setTaskKeyVisibility(input.type === 'password');
  });

  // 节点与任务表单提交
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
      closeDialog('node-dialog');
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
      max_duration_sec: readMaxDurationSec(),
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
      closeDialog('task-dialog');
      refreshAll();
    } catch (err) {
      $('task-form-error').textContent = err.message;
      $('task-form-error').classList.remove('hidden');
    }
  });

  // 本地免密模式：直接拉取版本号并进入工作台
  api('/api/v1/auth/me')
    .then((me) => showApp(me?.version))
    .catch(() => showApp(''));
})();

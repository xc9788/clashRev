(() => {
  "use strict";

  const $ = (selector, root = document) => root.querySelector(selector);
  const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));

  const STORAGE_KEY = "clashrev_admin_token";
  const TABS = ["dashboard", "sources", "profiles", "health", "report"];
  const PAGE_META = {
    dashboard: ["CONTROL ROOM", "总览"],
    sources: ["UPSTREAM SOURCES", "订阅源"],
    profiles: ["STABLE ENDPOINTS", "输出订阅"],
    health: ["LIVENESS MATRIX", "节点健康"],
    report: ["HEALTH REPORT", "体检报告"],
  };
  // Approximate country centroids for the dependency-free SVG world map.
  const COUNTRY_COORDS = {
    HK: [22.3, 114.2], TW: [23.7, 121.0], MO: [22.2, 113.5], JP: [36.2, 138.2],
    SG: [1.35, 103.8], US: [39.8, -98.6], KR: [35.9, 127.8], GB: [55.4, -3.4],
    DE: [51.2, 10.4], FR: [46.2, 2.2], CA: [56.1, -106.3], AU: [-25.3, 133.8],
    NL: [52.1, 5.3], BY: [53.7, 27.9], RU: [61.5, 105.3], TR: [38.9, 35.2],
    ID: [-0.8, 113.9], IN: [20.6, 79.0], MY: [4.2, 101.9], TH: [15.9, 100.9],
    PH: [12.9, 121.8], VN: [14.1, 108.3], AE: [23.4, 53.8], CN: [35.9, 104.2],
    CH: [46.8, 8.2], SE: [60.1, 18.6], NO: [60.5, 8.5], FI: [61.9, 25.7],
    DK: [56.3, 9.5], PL: [51.9, 19.1], ES: [40.5, -3.7], IT: [41.9, 12.6],
    IE: [53.1, -8.2], BE: [50.5, 4.5], AT: [47.5, 14.6], CZ: [49.8, 15.5],
    HU: [47.2, 19.5], RO: [45.9, 25.0], UA: [48.4, 31.2], IL: [31.0, 34.9],
    SA: [23.9, 45.1], ZA: [-30.6, 22.9], BR: [-14.2, -51.9], MX: [23.6, -102.6],
    AR: [-38.4, -63.6], CL: [-35.7, -71.5], NZ: [-40.9, 174.9], PT: [39.4, -8.2],
    GR: [39.1, 21.8], EG: [26.8, 30.8], PK: [30.4, 69.3], BD: [23.7, 90.4],
    KH: [12.6, 104.9], MM: [21.9, 95.9], MN: [46.9, 103.8], NP: [28.4, 84.1],
    LK: [7.9, 80.8], KZ: [48.0, 66.9], IR: [32.4, 53.7], IQ: [33.2, 43.7],
    QA: [25.4, 51.2], KW: [29.3, 47.5], OM: [21.5, 55.9], JO: [30.6, 36.2],
    CO: [4.6, -74.3], PE: [-9.2, -75.0], VE: [6.4, -66.6], EC: [-1.8, -78.2],
    UY: [-32.5, -55.8], PY: [-23.4, -58.4], BO: [-16.3, -63.6], CR: [9.7, -83.8],
    PA: [8.5, -80.8], PR: [18.2, -66.6],
  };

  const GROUP_LABELS = {
    region: "按国家/地区分组",
    region_auto: "地区自动测速组",
    global: "不按地区分组",
    custom: "自定义分组",
  };
  const GROUP_BY_LABELS = {
    region: "国家/地区",
    source: "订阅来源",
    protocol: "节点协议",
    custom: "自定义",
  };
  const GROUP_TYPE_LABELS = {
    select: "手动选择",
    "url-test": "自动测速",
    fallback: "故障转移",
    "load-balance": "负载均衡",
    smart: "智能选择",
  };
  const POLICY_LABELS = {
    interval: "固定间隔",
    daily: "每日定时",
    on_demand: "按需刷新",
    manual: "仅手动",
  };
  const SOURCE_STATUS_LABELS = {
    ok: "正常",
    pending: "待拉取",
    error: "异常",
    expired: "已过期",
    disabled: "已停用",
    stale: "待刷新",
  };
  const STATUS_LABELS = {
    alive: "可用",
    dead: "不可用",
    unverified: "未验证",
    pending: "待检测",
    ok: "正常",
    success: "成功",
    warn: "注意",
    error: "异常",
    direct: "直连",
    reject: "拒绝",
    "load-balance": "负载均衡",
  };

  const ICONS = {
    plus: `<svg class="icon" viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>`,
    refresh: `<svg class="icon" viewBox="0 0 24 24"><path d="M20 11a8 8 0 1 0-2.3 6.7"/><path d="M20 4v7h-7"/></svg>`,
    pulse: `<svg class="icon" viewBox="0 0 24 24"><path d="M3 12h4l2.2-6 4.4 12L16.2 12H21"/></svg>`,
    copy: `<svg class="icon" viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1"/></svg>`,
    external: `<svg class="icon" viewBox="0 0 24 24"><path d="M14 4h6v6M20 4l-9 9"/><path d="M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5"/></svg>`,
    edit: `<svg class="icon" viewBox="0 0 24 24"><path d="m4 16-.7 4.7L8 20l11-11a2.8 2.8 0 0 0-4-4z"/><path d="m13.5 6.5 4 4"/></svg>`,
    trash: `<svg class="icon" viewBox="0 0 24 24"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/><path d="M10 11v5M14 11v5"/></svg>`,
    download: `<svg class="icon" viewBox="0 0 24 24"><path d="M12 3v12m0 0 4-4m-4 4-4-4"/><path d="M4 19h16"/></svg>`,
    upload: `<svg class="icon" viewBox="0 0 24 24"><path d="M12 17V5m0 0 4 4m-4-4-4 4"/><path d="M4 20h16"/></svg>`,
    alert: `<svg class="icon" viewBox="0 0 24 24"><path d="M12 3 2.8 20h18.4z"/><path d="M12 9v5M12 17.2v.1"/></svg>`,
    search: `<svg class="icon" viewBox="0 0 24 24"><circle cx="11" cy="11" r="7"/><path d="m20 20-4-4"/></svg>`,
    database: `<svg class="icon" viewBox="0 0 24 24"><ellipse cx="12" cy="5.5" rx="8" ry="3"/><path d="M4 5.5v6c0 1.7 3.6 3 8 3s8-1.3 8-3v-6"/><path d="M4 11.5v6c0 1.7 3.6 3 8 3s8-1.3 8-3v-6"/></svg>`,
    stack: `<svg class="icon" viewBox="0 0 24 24"><path d="M4 6.5A2.5 2.5 0 0 1 6.5 4H17l3 3v10.5a2.5 2.5 0 0 1-2.5 2.5h-11A2.5 2.5 0 0 1 4 17.5z"/><path d="M8 9h7M8 13h7M8 17h4"/></svg>`,
    globe: `<svg class="icon" viewBox="0 0 24 24"><circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a15 15 0 0 1 0 18M12 3a15 15 0 0 0 0 18"/></svg>`,
    check: `<svg class="icon" viewBox="0 0 24 24"><path d="m5 12 4 4L19 6"/></svg>`,
    close: `<svg class="icon" viewBox="0 0 24 24"><path d="m6 6 12 12M18 6 6 18"/></svg>`,
    play: `<svg class="icon" viewBox="0 0 24 24"><path d="m8 5 11 7-11 7z"/></svg>`,
    shield: `<svg class="icon" viewBox="0 0 24 24"><path d="M12 3 5 6v5c0 4.6 3 8.4 7 10 4-1.6 7-5.4 7-10V6z"/><path d="m9 12 2 2 4-4"/></svg>`,
    sparkles: `<svg class="icon" viewBox="0 0 24 24"><path d="m12 3 1.8 5.2L19 10l-5.2 1.8L12 17l-1.8-5.2L5 10l5.2-1.8z"/><path d="m18 14 .8 2.2L21 17l-2.2.8L18 20l-.8-2.2L15 17l2.2-.8z"/></svg>`,
  };

  const state = {
    data: null,
    tab: "dashboard",
    adminToken: sessionStorage.getItem(STORAGE_KEY) || "",
    modalOpen: false,
    modalOnClose: null,
    confirmResolve: null,
    nodeInventory: null,
    countrySnapshot: null,
    nodesLoading: false,
    countryLoading: false,
    nodesSeq: 0,
    nodeFilter: { q: "", source_id: "", country: "", status: "", limit: 500 },
    searchTimer: null,
    pollTimer: null,
    refreshingAll: false,
    preview: null,
    report: null,
    reportLoading: false,
    reportError: "",
  };

  class UnauthorizedError extends Error {}

  document.addEventListener("DOMContentLoaded", init);

  async function init() {
    bindEvents();
    const hash = location.hash.replace(/^#/, "");
    if (TABS.includes(hash)) state.tab = hash;
    await boot();
    state.pollTimer = window.setInterval(() => {
      if (!document.hidden && !state.modalOpen && !$("#login-screen:not([hidden])")) {
        loadData({ silent: true });
      }
    }, 20000);
  }

  async function boot() {
    try {
      await loadData({ silent: false });
      hideLogin();
    } catch (error) {
      if (error instanceof UnauthorizedError) {
        showLogin(state.adminToken ? "管理令牌无效或已变更，请重新输入。" : "");
        return;
      }
      renderFatal(error);
    }
  }

  async function loadData({ silent }) {
    const data = await api("/api/bootstrap");
    state.data = data;
    updateChrome();
    if (!silent || (!state.modalOpen && !document.activeElement?.matches("input, textarea, select"))) {
      renderApp();
    }
    if (!state.modalOpen) {
      loadCountrySnapshot();
    }
    if (state.tab === "health" && !state.nodeInventory && !state.nodesLoading) {
      loadNodes();
    }
    if (state.tab === "report" && !state.report && !state.reportLoading) {
      loadReport();
    }
  }

  async function api(path, options = {}) {
    const headers = new Headers(options.headers || {});
    headers.set("Accept", "application/json");
    if (options.body && typeof options.body !== "string") {
      headers.set("Content-Type", "application/json");
      options.body = JSON.stringify(options.body);
    }
    if (state.adminToken) headers.set("X-Admin-Token", state.adminToken);
    let response;
    try {
      response = await fetch(path, { ...options, headers });
    } catch (error) {
      throw new Error("无法连接本地服务，请确认 ClashRev 正在运行。");
    }
    const text = await response.text();
    let payload = null;
    if (text) {
      try {
        payload = JSON.parse(text);
      } catch {
        payload = null;
      }
    }
    if (response.status === 401) {
      throw new UnauthorizedError("unauthorized");
    }
    if (!response.ok) {
      const message = payload?.error?.message || `请求失败（HTTP ${response.status}）`;
      throw new Error(message);
    }
    return payload;
  }

  function bindEvents() {
    $$(".nav-item").forEach((button) => {
      button.addEventListener("click", () => switchTab(button.dataset.tab));
    });
    document.addEventListener("click", handleActionClick);
    document.addEventListener("keydown", (event) => {
      if (event.key === "Escape" && state.modalOpen) closeModal();
      if (event.key === "Enter" && event.target.matches("[data-rule-input]")) {
        event.preventDefault();
        runRuleLab();
      }
    });
    $("#login-form").addEventListener("submit", handleLogin);
    $("#logout-btn").addEventListener("click", logout);
    document.addEventListener("click", (event) => {
      const button = event.target.closest("[data-health-status]");
      if (!button) return;
      state.nodeFilter.status = button.dataset.healthStatus || "";
      $$("[data-health-status]").forEach((item) => item.classList.toggle("is-active", item === button));
      loadNodes();
    });
    window.addEventListener("hashchange", () => {
      const tab = location.hash.replace(/^#/, "");
      if (TABS.includes(tab) && tab !== state.tab) {
        state.tab = tab;
        renderApp();
        updateNav();
        if (tab === "health") loadNodes();
      }
    });
    document.addEventListener("input", (event) => {
      if (event.target.matches("[data-rule-input]")) {
        syncRuleLabField(event.target);
      }
      if (event.target.matches("[data-health-search]")) {
        state.nodeFilter.q = event.target.value;
        clearTimeout(state.searchTimer);
        state.searchTimer = window.setTimeout(loadNodes, 280);
      }
      if (event.target.matches("[data-health-status]")) {
        state.nodeFilter.status = event.target.value;
        loadNodes();
      }
    });
    document.addEventListener("change", (event) => {
      if (event.target.matches("[data-rule-input]")) {
        syncRuleLabField(event.target);
      }
    });
  }

  function switchTab(tab) {
    if (!TABS.includes(tab) || state.tab === tab) return;
    state.tab = tab;
    history.replaceState(null, "", `#${tab}`);
    updateNav();
    updatePageTitle();
    renderApp();
    if (tab === "health") {
      loadNodes();
    }
    if (tab === "report") {
      loadReport();
    }
  }

  function updateNav() {
    $$(".nav-item").forEach((button) => {
      button.classList.toggle("is-active", button.dataset.tab === state.tab);
    });
  }

  function updatePageTitle() {
    const [eyebrow, title] = PAGE_META[state.tab] || PAGE_META.dashboard;
    $("#page-eyebrow").textContent = eyebrow;
    $("#page-title").textContent = title;
  }

  function updateChrome() {
    const data = state.data;
    if (!data) return;
    $("#nav-source-count").textContent = data.overview.sources;
    $("#nav-profile-count").textContent = data.overview.profiles;
    $("#sidebar-version").textContent = `v${data.settings.version || "dev"}`;
    $("#footer-runtime").textContent = `纯 Go · ${data.settings.timezone} · v${data.settings.version || "dev"}`;
    $("#logout-btn").hidden = !data.settings.admin_required;
    const chip = $("#live-chip");
    if (data.overview.sources_error > 0 || data.overview.sources_expired > 0) {
      chip.innerHTML = `<span class="status-dot is-warn"></span><span>${data.overview.sources_error + data.overview.sources_expired} 个源需关注</span>`;
      chip.classList.add("is-warn");
    } else {
      chip.innerHTML = `<span class="status-dot is-live"></span><span>服务在线</span>`;
      chip.classList.remove("is-warn");
    }
    updatePageTitle();
  }

  function renderApp() {
    if (!state.data) return;
    updateChrome();
    updateNav();
    const content = $("#content");
    if (state.tab === "dashboard") content.innerHTML = dashboardTemplate();
    else if (state.tab === "sources") content.innerHTML = sourcesTemplate();
    else if (state.tab === "profiles") content.innerHTML = profilesTemplate();
    else if (state.tab === "report") content.innerHTML = reportTemplate();
    else {
      content.innerHTML = healthTemplate();
      renderHealthDynamic();
    }
  }

  function renderFatal(error) {
    $("#app").hidden = false;
    $("#login-screen").hidden = true;
    $("#content").innerHTML = `
      <div class="empty-state">
        <span class="empty-icon">${ICONS.alert}</span>
        <h3>无法加载控制台</h3>
        <p>${esc(error?.message || "未知错误")}</p>
        <button class="btn btn-primary" data-action="retry" type="button">重新连接</button>
      </div>`;
  }

  /* ---------------- templates ---------------- */

  function dashboardTemplate() {
    const { overview, sources, profiles, events } = state.data;
    const enabledSources = sources.filter((source) => source.enabled).length;
    const readyProfiles = profiles.filter((profile) => profile.enabled && profile.ready).length;
    const healthRate = overview.nodes ? Math.round((overview.alive / overview.nodes) * 100) : 0;
    const lastRefresh = overview.last_refresh_at ? relTime(overview.last_refresh_at) : "尚未同步";
    const sourceRows = sources.slice(0, 4).map(miniSourceRow).join("");
    const eventRows = events.slice(0, 5).map(eventRow).join("");
    const countryData = state.countrySnapshot || state.nodeInventory;
    const countries = (countryData?.countries || []).filter((country) => country.alive > 0).slice(0, 7);

    return `
      <section class="hero">
        <div class="hero-copy">
          <div class="hero-status"><span class="status-dot is-live"></span> LOCAL ENGINE / READY</div>
          <h2>把多个订阅，<br>整理成<em>一条稳定地址</em>。</h2>
          <p>聚合你的 Clash 订阅，过滤掉不可用节点，按国家/地区自动分组。输出地址保持不变，节点、地区和策略组在后台自动更新。</p>
          <div class="hero-meta">
            <span>最近同步 <b>${esc(lastRefresh)}</b></span>
            <span>存活率 <b>${healthRate}%</b></span>
            <span>覆盖地区 <b>${overview.regions}</b></span>
          </div>
        </div>
        <div class="hero-actions">
          <button class="btn btn-primary" data-action="add-source" type="button"><span>添加订阅源</span>${ICONS.plus}</button>
          <button class="btn" data-action="add-profile" type="button"><span>创建输出订阅</span>${ICONS.stack}</button>
          <button class="btn btn-ghost" data-action="open-health" type="button"><span>查看节点矩阵</span>${ICONS.pulse}</button>
          <button class="btn btn-ghost" data-action="open-report" type="button"><span>体检报告</span>${ICONS.shield}</button>
        </div>
      </section>

      <div class="stats-grid">
        ${statCard("订阅源", overview.sources, `${enabledSources} 个启用`, `${overview.sources_error} 异常 · ${overview.sources_expired} 过期`, ICONS.database, "")}
        ${statCard("存活节点", overview.alive, `共 ${overview.nodes} 个`, `${overview.dead} 不可用 · ${overview.unverified} 未验证`, ICONS.pulse, "is-blue")}
        ${statCard("输出订阅", overview.profiles, `${readyProfiles} 个就绪`, `${overview.profiles_enabled} 个启用中`, ICONS.stack, "is-purple")}
        ${statCard("覆盖地区", overview.regions, "按节点名称识别", `${overview.pending} 个节点待检测`, ICONS.globe, "is-amber")}
      </div>

      <div class="layout-2">
        <section class="panel">
          <div class="panel-head">
            <div><h3>订阅源状态</h3><p>最近一次拉取与节点存活概况</p></div>
            <button class="btn btn-small" data-action="open-sources" type="button">管理</button>
          </div>
          <div class="panel-body">
            ${sourceRows || emptyInline("还没有订阅源", "添加一个 Clash 订阅地址，或直接导入订阅文件，ClashRev 会自动检测节点。", "add-source", "添加订阅源")}
          </div>
        </section>
        <section class="panel">
          <div class="panel-head">
            <div><h3>最近动态</h3><p>刷新、检测与配置操作</p></div>
          </div>
          <div class="panel-body">
            ${eventRows || `<p class="form-note">尚无运行记录。添加订阅源后，这里会展示刷新和检测日志。</p>`}
          </div>
        </section>
      </div>

      <div class="layout-2">
        <section class="panel">
          <div class="panel-head">
            <div><h3>地区覆盖</h3><p>存活节点的地区分布，最多展示 7 个</p></div>
            <span class="badge blue">${overview.regions} regions</span>
          </div>
          <div class="panel-body">
            ${countryBars(countries)}
          </div>
        </section>
        <section class="panel">
          <div class="panel-head"><div><h3>工作流</h3><p>从订阅地址到可导入配置</p></div></div>
          <div class="panel-body">
            <div class="steps">
              <div class="step"><span class="step-num">01</span><h4>接入源</h4><p>支持带 token 的 Clash 订阅地址，也可以直接导入订阅文件。</p></div>
              <div class="step"><span class="step-num">02</span><h4>筛选存活</h4><p>TCP 探测节点，只把通过的节点写入输出配置。</p></div>
              <div class="step"><span class="step-num">03</span><h4>稳定输出</h4><p>按国家/地区分组，复制订阅地址到 Clash 客户端。</p></div>
            </div>
          </div>
        </section>
      </div>`;
  }

  function statCard(label, value, foot, note, icon, extra) {
    return `
      <article class="stat ${extra}">
        <div class="stat-label"><span>${esc(label)}</span>${icon}</div>
        <div class="stat-value">${fmtNumber(value)}<small>${esc(label === "存活节点" ? "nodes" : label === "覆盖地区" ? "regions" : "")}</small></div>
        <div class="stat-foot"><b>${esc(foot)}</b> · ${esc(note)}</div>
      </article>`;
  }

  function miniSourceRow(source) {
    const initial = (source.name || "?").trim().slice(0, 1).toUpperCase();
    const isFile = source.kind === "file";
    const origin = isFile ? `本地文件 · ${source.file_name || "已导入"}` : urlHost(source.url);
    const policy = isFile ? "本地快照" : (POLICY_LABELS[source.refresh_policy] || source.refresh_policy);
    return `
      <div class="mini-row">
        <span class="mini-avatar">${esc(initial)}</span>
        <div class="mini-main">
          <strong>${esc(source.name)}</strong>
          <small>${esc(origin)} · ${esc(policy)}</small>
        </div>
        <div class="mini-value"><b>${source.alive_count}</b> / ${source.health_total || source.proxy_count || 0}</div>
        ${statusBadge(source.status, SOURCE_STATUS_LABELS)}
      </div>`;
  }

  function eventRow(event) {
    return `
      <div class="event-row">
        <span class="event-mark ${esc(event.level)}"></span>
        <div class="event-main">
          <p>${esc(event.message)}</p>
          <time>${esc(relTime(event.at))}</time>
        </div>
      </div>`;
  }

  function countryBars(countries) {
    if (!countries.length) {
      return `<p class="form-note">${state.countrySnapshot ? "暂无可统计的地区数据。添加订阅源并运行健康检测后会显示。" : "正在读取地区分布…"}</p>`;
    }
    const max = Math.max(...countries.map((country) => country.alive || 0), 1);
    return `<div class="country-bars">${countries.map((country) => {
      const width = country.alive ? Math.max(4, Math.round((country.alive / max) * 100)) : 0;
      return `
        <div class="country-bar-row">
          <span class="country-bar-name">${esc(country.flag || "🌐")} ${esc(country.name)}</span>
          <span class="country-bar-track"><i style="width:${width}%"></i></span>
          <span class="country-bar-value"><b>${country.alive}</b>/${country.total}</span>
        </div>`;
    }).join("")}</div>`;
  }

  function sourcesTemplate() {
    const { sources } = state.data;
    return `
      <div class="section-head">
        <div><h2>订阅源</h2><p>接入带 token 的 Clash 订阅地址，或直接导入订阅文件；支持批量迁移与备份。</p></div>
        <div class="section-head-actions">
          <button class="btn" data-action="batch-import" type="button">${ICONS.upload} 批量导入</button>
          <button class="btn" data-action="export-sources" type="button" ${sources.length ? "" : "disabled"}>${ICONS.download} 导出全部</button>
          <button class="btn btn-primary" data-action="add-source" type="button">${ICONS.plus} 添加订阅源</button>
        </div>
      </div>
      ${sources.length ? `<div class="card-grid">${sources.map(sourceCard).join("")}</div>` : `
        <div class="empty-state">
          <span class="empty-icon">${ICONS.database}</span>
          <h3>还没有订阅源</h3>
          <p>粘贴机场提供的 Clash 订阅地址，或上传已下载的 Clash / Mihomo 订阅文件。ClashRev 会保留最近一次成功拉取的节点，源临时不可用时不会清空输出。</p>
          <button class="btn btn-primary" data-action="add-source" type="button">${ICONS.plus} 添加第一个订阅源</button>
        </div>`}`;
  }

  function sourceCard(source) {
    const status = source.status || "pending";
    const isFile = source.kind === "file";
    const displayURL = isFile ? `本地文件 · ${source.file_name || "已导入"}` : maskURL(source.url);
    const policy = isFile ? "本地快照" : (POLICY_LABELS[source.refresh_policy] || source.refresh_policy);
    const policyDetail = isFile ? "" : source.refresh_policy === "interval" ? ` · ${source.interval_minutes}m` : source.refresh_policy === "daily" ? ` · ${esc(source.daily_at)}` : "";
    const expiry = isFile ? "本地文件" : expiryLabel(source.expires_at);
    const traffic = trafficLabel(source.user_info);
    const next = isFile ? "不会自动刷新" : source.next_refresh_at ? relTime(source.next_refresh_at) : (source.refresh_policy === "manual" ? "仅手动" : "按需");
    return `
      <article class="entity-card status-${esc(status)}">
        <div class="card-top">
          <div class="card-title">
            <h3 title="${esc(source.name)}">${esc(source.name)}</h3>
            <p title="${esc(isFile ? source.file_name || "已导入的订阅文件" : source.url)}">${esc(displayURL)}</p>
          </div>
          <div class="card-actions">
            ${isFile ? "" : `<button class="icon-btn" data-action="refresh-source" data-id="${esc(source.id)}" title="立即刷新" type="button">${ICONS.refresh}</button>`}
            <button class="icon-btn" data-action="check-source" data-id="${esc(source.id)}" title="检测节点" type="button">${ICONS.pulse}</button>
            <button class="icon-btn" data-action="edit-source" data-id="${esc(source.id)}" title="${isFile ? "编辑或重新导入" : "编辑"}" type="button">${ICONS.edit}</button>
            <button class="icon-btn danger" data-action="delete-source" data-id="${esc(source.id)}" title="删除" type="button">${ICONS.trash}</button>
          </div>
        </div>
        <div class="chip-row" style="margin-top:10px">
          ${statusBadge(status, SOURCE_STATUS_LABELS)}
          <span class="badge">${esc(policy)}${policyDetail}</span>
          ${source.proxy ? `<span class="badge" title="拉取订阅时使用独立代理">代理拉取</span>` : ""}
          ${source.enabled ? "" : `<span class="badge">已停用</span>`}
        </div>
        <div class="card-metrics">
          <div class="metric"><small>节点</small><b>${source.proxy_count || 0}</b></div>
          <div class="metric"><small>存活</small><b>${source.alive_count}<span> / ${source.health_total || 0}</span></b></div>
          <div class="metric"><small>被引用</small><b>${source.used_by}<span> cfg</span></b></div>
        </div>
        <div class="meta-list">
          <div class="meta-item"><span>上次同步</span><b>${esc(source.last_success_at ? relTime(source.last_success_at) : "尚未成功")}</b></div>
          <div class="meta-item"><span>下次刷新</span><b>${esc(next)}</b></div>
          <div class="meta-item"><span>${isFile ? "来源" : "订阅到期"}</span><b>${esc(expiry)}</b></div>
          ${traffic ? `<div class="meta-item"><span>流量</span><b>${esc(traffic)}</b></div>` : ""}
        </div>
        ${source.last_error ? `<div class="card-warning">${ICONS.alert}<span title="${esc(source.last_error)}">${esc(truncate(source.last_error, 120))}</span></div>` : ""}
        <div class="card-foot">
          <span class="meta">${isFile ? "本地快照，需重新导入更新" : source.enabled ? "自动刷新已启用" : "自动刷新已停用"}</span>
          <span class="meta">${esc(source.status === "expired" ? "更新地址后可强制刷新" : isFile ? `导入于 ${source.last_fetch_at ? relTime(source.last_fetch_at) : "刚刚"}` : source.last_fetch_at ? `拉取于 ${relTime(source.last_fetch_at)}` : "等待首次拉取")}</span>
        </div>
      </article>`;
  }

  function profilesTemplate() {
    const { profiles } = state.data;
    return `
      <div class="section-head">
        <div><h2>输出订阅</h2><p>每个配置都有独立的稳定 token 地址，可单独选择源、筛选节点和分组方式。</p></div>
        <button class="btn btn-primary" data-action="add-profile" type="button">${ICONS.plus} 创建输出订阅</button>
      </div>
      ${profiles.length ? `<div class="card-grid">${profiles.map(profileCard).join("")}</div>` : `
        <div class="empty-state">
          <span class="empty-icon">${ICONS.stack}</span>
          <h3>还没有输出配置</h3>
          <p>选择一个或多个订阅源，ClashRev 会生成一条可以导入 Clash / Mihomo 的稳定订阅地址。</p>
          <button class="btn btn-primary" data-action="add-profile" type="button" ${state.data.sources.length ? "" : "disabled"}>${ICONS.plus} 创建输出配置</button>
          ${state.data.sources.length ? "" : `<p class="form-note">请先添加订阅源。</p>`}
        </div>`}`;
  }

  function profileGroupLabel(profile) {
    const dimensions = profile?.group_by;
    if (Array.isArray(dimensions)) {
      if (!dimensions.length) {
        return (profile.custom_groups || []).length ? "自定义分组" : "单节点池";
      }
      const names = dimensions.map((dimension) => GROUP_BY_LABELS[dimension] || dimension).join(" + ");
      const type = GROUP_TYPE_LABELS[profile.group_type] || GROUP_TYPE_LABELS.select;
      return `${names} · ${type}`;
    }
    return GROUP_LABELS[profile?.group_mode] || profile?.group_mode || "按国家/地区分组";
  }

  function profileCard(profile) {
    const url = subscriptionURL(profile);
    const status = !profile.enabled ? "disabled" : profile.ready ? "ok" : "pending";
    const warning = profile.warning;
    const sourceNames = (profile.source_ids || []).map((id) => state.data.sources.find((source) => source.id === id)?.name).filter(Boolean);
    return `
      <article class="entity-card status-${esc(status)}">
        <div class="card-top">
          <div class="card-title">
            <h3>${esc(profile.name)}</h3>
            <p>${sourceNames.length ? esc(sourceNames.join(" · ")) : "订阅源已移除"}</p>
          </div>
          <div class="card-actions">
            <button class="icon-btn" data-action="preview-profile" data-id="${esc(profile.id)}" title="预览配置" type="button">${ICONS.play}</button>
            <button class="icon-btn" data-action="edit-profile" data-id="${esc(profile.id)}" title="编辑" type="button">${ICONS.edit}</button>
            <button class="icon-btn danger" data-action="delete-profile" data-id="${esc(profile.id)}" title="删除" type="button">${ICONS.trash}</button>
          </div>
        </div>
        <div class="sub-box">
          <code title="${esc(url)}">${esc(url)}</code>
          <button class="icon-btn" data-action="copy-profile" data-id="${esc(profile.id)}" title="复制订阅地址" type="button">${ICONS.copy}</button>
          <button class="icon-btn" data-action="open-profile" data-id="${esc(profile.id)}" title="打开订阅" type="button">${ICONS.external}</button>
        </div>
        <div class="card-metrics">
          <div class="metric"><small>可用 / 节点</small><b>${profile.included_count}<span> / ${profile.node_count}</span></b></div>
          <div class="metric"><small>地区</small><b>${profile.region_count}</b></div>
          <div class="metric"><small>引用源</small><b>${(profile.source_ids || []).length}</b></div>
        </div>
        <div class="chip-row">
          ${statusBadge(status === "ok" ? "ok" : status, { ok: "就绪", disabled: "已停用", pending: "待检测" })}
          <span class="badge blue">${esc(profileGroupLabel(profile))}</span>
          <span class="badge">${profile.only_alive ? "仅存活节点" : "包含全部节点"}</span>
          <span class="badge">${profile.client_update_hours}h 更新</span>
        </div>
        ${warning ? `<div class="card-warning">${ICONS.alert}<span>${esc(warning)}</span></div>` : ""}
        <div class="card-foot">
          <span class="meta">${profile.last_served_at ? `最近读取 ${relTime(profile.last_served_at)}` : "尚未被客户端读取"}</span>
          <div class="chip-row">
            <button class="btn btn-small btn-ghost" data-action="lucky-profile" data-id="${esc(profile.id)}" type="button">${ICONS.sparkles} 幸运</button>
            <button class="btn btn-small btn-ghost" data-action="preview-profile" data-id="${esc(profile.id)}" type="button">${ICONS.play} 预览</button>
            <button class="btn btn-small btn-soft" data-action="refresh-profile" data-id="${esc(profile.id)}" type="button">${ICONS.refresh} 刷新</button>
            <button class="btn btn-small" data-action="rotate-profile" data-id="${esc(profile.id)}" type="button">轮换 token</button>
          </div>
        </div>
      </article>`;
  }

  async function openLucky(profileID) {
    const profile = state.data.profiles.find((item) => item.id === profileID);
    try {
      const lucky = await api(`/api/profiles/${encodeURIComponent(profileID)}/lucky`);
      const base = (state.data?.settings?.public_base_url || window.location.origin).replace(/\/$/, "");
      const url = base + lucky.lucky_path;
      const node = lucky.node || {};
      const latency = node.latency_ms ? `${node.latency_ms} ms` : "未记录";
      openModal(`
        <div class="modal-head">
          <div><h2>今日幸运节点</h2><p>每天 0 点按当地时区自动换一个可用节点</p></div>
          <button class="icon-btn modal-close" data-action="close-modal" type="button" aria-label="关闭">${ICONS.close}</button>
        </div>
        <div class="modal-body">
          <div class="lucky-hero">
            <span class="lucky-spark">${ICONS.sparkles}</span>
            <div>
              <small>${esc(lucky.date)} · ${profile ? esc(profile.name) : "输出订阅"}</small>
              <h3>${esc(node.name || "未知节点")}</h3>
              <p>${esc(node.type || "")} · ${esc(node.source_name || "")} · ${esc(latency)}</p>
            </div>
            ${statusBadge(node.alive ? "alive" : "pending", STATUS_LABELS)}
          </div>
          <div class="preview-stats">
            <div><small>候选节点</small><b>${lucky.candidates || 0}</b></div>
            <div><small>抽取日期</small><b class="lucky-date">${esc(lucky.date)}</b></div>
            <div><small>地区</small><b>${esc(node.country?.name || "未知")}</b></div>
            <div><small>延迟</small><b>${node.latency_ms ? `${node.latency_ms}ms` : "—"}</b></div>
          </div>
          <p class="form-note">这是一条独立的临时订阅地址，只包含今天抽中的节点；明天会自动换成另一个节点，普通订阅地址不受影响。</p>
          <div class="sub-box">
            <code title="${esc(url)}">${esc(url)}</code>
          </div>
        </div>
        <div class="modal-foot">
          <span class="left"><button class="btn btn-ghost" data-action="open-lucky" data-url="${escAttr(url)}" type="button">${ICONS.external} 打开</button></span>
          <button class="btn" data-action="close-modal" type="button">关闭</button>
          <button class="btn btn-primary" data-action="copy-lucky" data-url="${escAttr(url)}" type="button">${ICONS.copy} 复制幸运订阅</button>
        </div>`, { small: true });
    } catch (error) {
      if (error instanceof UnauthorizedError) {
        handleUnauthorized();
        return;
      }
      toast(error.message, "warn");
    }
  }

  async function loadReport({ silent = false } = {}) {
    if (state.reportLoading) return;
    state.reportLoading = true;
    if (!silent) state.reportError = "";
    if (state.tab === "report") renderApp();
    try {
      const report = await api("/api/report");
      state.report = report;
      state.reportError = "";
    } catch (error) {
      if (error instanceof UnauthorizedError) {
        handleUnauthorized();
        return;
      }
      state.reportError = error.message;
    } finally {
      state.reportLoading = false;
      if (state.tab === "report") renderApp();
    }
  }

  function scoreClass(score) {
    if (score >= 75) return "is-good";
    if (score >= 60) return "is-mid";
    return "is-bad";
  }

  function reportTemplate() {
    if (!state.report && state.reportLoading) {
      return `<div class="loading-panel" style="min-height:320px"><span class="spinner"></span><p>正在整理订阅、节点质量和机场排行榜…</p></div>`;
    }
    if (!state.report) {
      return `
        <div class="empty-state" style="min-height:320px">
          <span class="empty-icon">${ICONS.shield}</span>
          <h3>体检报告暂时不可用</h3>
          <p>${esc(state.reportError || "请稍后重试。")}</p>
          <button class="btn btn-primary" data-action="refresh-report" type="button">重新体检</button>
        </div>`;
    }
    const report = state.report;
    const sources = report.sources || [];
    const profiles = report.profiles || [];
    const regions = report.regions || [];
    const cemetery = report.cemetery || { total: 0, recent_7d: 0, records: [] };
    const warnings = report.warnings || [];
    const score = Number(report.score || 0);
    const grade = report.grade || "E";
    const gradeClass = `grade-${grade.toLowerCase()}`;
    const overview = report.overview || {};
    const maxRegionAlive = Math.max(1, ...regions.map((region) => region.alive || 0));

    const sourceRows = sources.map((source) => {
      const expiry = !source.expires_at ? "—" : source.expire_days < 0 ? "已过期" : `${source.expire_days} 天后`;
      return `<tr>
        <td class="mono">${source.rank}</td>
        <td><strong>${esc(source.name)}</strong><small>${source.kind === "file" ? "本地文件" : esc(source.status)}${source.used_by ? ` · ${source.used_by} 个输出引用` : ""}</small></td>
        <td><span class="score-pill ${scoreClass(source.score)}">${source.score} · ${esc(source.grade)}</span></td>
        <td class="mono">${source.alive}/${source.nodes}</td>
        <td class="mono">${source.median_latency_ms ? `${source.median_latency_ms}ms` : "—"}</td>
        <td class="mono">${Math.round((source.stability || 0) * 100)}%</td>
        <td class="mono">+${source.added_7d} / −${source.removed_7d}</td>
        <td>${esc(expiry)}</td>
      </tr>`;
    }).join("");

    const profileRows = profiles.map((profile) => {
      const good = profile.enabled && profile.ready;
      return `<div class="report-profile">
        ${statusBadge(good ? "ok" : profile.enabled ? "warn" : "disabled", { ok: "就绪", warn: "待处理", disabled: "已停用" })}
        <strong>${esc(profile.name)}</strong>
        <span class="report-profile-meta">${profile.included_count || 0} 节点 · ${profile.region_count || 0} 地区</span>
        <small>${esc(profile.warning || "")}</small>
      </div>`;
    }).join("");

    const regionRows = regions.slice(0, 12).map((region) => `
      <div class="report-region-row">
        <span>${esc(region.flag || "🌐")} ${esc(region.name)}</span>
        <div class="report-region-track"><i style="width:${Math.max(6, Math.round((region.alive / maxRegionAlive) * 100))}%"></i></div>
        <small>${region.alive}/${region.total}${region.avg_latency_ms ? ` · ${region.avg_latency_ms}ms` : ""}</small>
      </div>`).join("");

    const cemeteryRows = (cemetery.records || []).map((record) => `
      <tr>
        <td><strong>${esc(record.name)}</strong><small>${esc(record.type || "")} · ${esc(record.country?.name || "未知地区")}</small></td>
        <td>${esc(record.source_name || "已删除来源")}</td>
        <td class="mono">${record.alive_days} 天</td>
        <td class="mono">${record.last_latency_ms ? `${record.last_latency_ms}ms` : "—"}</td>
        <td>${esc(relTime(record.disappeared_at))}</td>
      </tr>`).join("");

    return `
      <div class="section-head">
        <div><h2>体检报告</h2><p>把订阅、节点质量、机场稳定性和最近换血整理成一张可行动的体检卡。</p></div>
        <button class="btn btn-primary" data-action="refresh-report" type="button" ${state.reportLoading ? "disabled" : ""}>${ICONS.refresh} ${state.reportLoading ? "整理中…" : "重新体检"}</button>
      </div>

      <div class="report-hero">
        <div class="report-score ${gradeClass}">
          <div class="score-ring" style="--score:${score}"><span><b>${score}</b><small>/100</small></span></div>
          <div>
            <span class="badge ${score >= 75 ? "ok" : score >= 60 ? "warn" : "error"}">${esc(grade)} 级</span>
            <h3>${score >= 75 ? "网络状态良好" : score >= 60 ? "有几项值得关注" : "建议尽快处理"}</h3>
            <p>生成于 ${esc(fmtDateTime(report.generated_at))} · 只读取本地快照与健康缓存，不发起网络请求。</p>
          </div>
        </div>
        <div class="report-stats">
          <div><small>订阅源</small><strong>${overview.sources || 0}</strong><span>${overview.sources_enabled || 0} 个启用</span></div>
          <div><small>节点</small><strong>${overview.nodes || 0}</strong><span>${overview.alive || 0} 可用</span></div>
          <div><small>覆盖地区</small><strong>${overview.regions || 0}</strong><span>${overview.dead || 0} 不可用</span></div>
          <div><small>节点墓地</small><strong>${cemetery.total || 0}</strong><span>近 7 天 ${cemetery.recent_7d || 0} 个</span></div>
        </div>
      </div>

      ${warnings.length ? `<div class="report-warnings">${warnings.map((warning) => `<div>${ICONS.alert}<span>${esc(warning)}</span></div>`).join("")}</div>` : `<div class="report-ok">${ICONS.check}<span>没有发现需要处理的问题，继续享受稳定的订阅吧。</span></div>`}

      <section class="panel report-panel">
        <div class="panel-head"><div><h3>机场排行榜</h3><p>综合存活率、稳定性、延迟、新鲜度和失败次数</p></div><span class="badge blue">${sources.length} 个来源</span></div>
        <div class="panel-body">
          ${sources.length ? `<div class="report-table-wrap"><table class="report-table">
            <thead><tr><th>#</th><th>来源</th><th>评分</th><th>可用</th><th>中位延迟</th><th>稳定性</th><th>7日 +/−</th><th>到期</th></tr></thead>
            <tbody>${sourceRows}</tbody>
          </table></div>` : emptyInline("还没有订阅源", "先添加一个 Clash 订阅地址或导入订阅文件，体检报告才有数据。", "add-source", "添加订阅源")}
        </div>
      </section>

      <div class="layout-2">
        <section class="panel report-panel">
          <div class="panel-head"><div><h3>输出订阅</h3><p>客户端实际能拿到多少节点和地区</p></div></div>
          <div class="panel-body">${profileRows || `<p class="form-note">还没有输出订阅。</p>`}</div>
        </section>
        <section class="panel report-panel">
          <div class="panel-head"><div><h3>地区分布</h3><p>按可用节点数量和平均延迟排序</p></div></div>
          <div class="panel-body">${regionRows || `<p class="form-note">暂无地区数据。</p>`}</div>
        </section>
      </div>

      <section class="panel report-panel">
        <div class="panel-head"><div><h3>节点墓地</h3><p>从机场消失的节点、存活天数和最后延迟</p></div><span class="badge ${cemetery.recent_7d ? "warn" : ""}">近 7 天 ${cemetery.recent_7d || 0} 个</span></div>
        <div class="panel-body">
          ${cemeteryRows ? `<div class="report-table-wrap"><table class="report-table">
            <thead><tr><th>节点</th><th>来源</th><th>存活</th><th>最后延迟</th><th>消失</th></tr></thead>
            <tbody>${cemeteryRows}</tbody>
          </table></div>` : `<div class="report-empty">${ICONS.shield}<div><strong>墓地空空如也</strong><p>还没有节点从订阅中消失。等机场换血后，这里会自动留下记录。</p></div></div>`}
        </div>
      </section>`;
  }

  function healthTemplate() {
    const sources = state.data.sources;
    const filter = state.nodeFilter;
    const statusButtons = [
      ["", "全部"], ["alive", "可用"], ["dead", "不可用"], ["unverified", "未验证"], ["pending", "待检测"],
    ].map(([value, label]) => `<button class="${filter.status === value ? "is-active" : ""}" data-health-status="${value}" type="button">${label}</button>`).join("");
    return `
      <div class="section-head">
        <div><h2>节点健康</h2><p>对拉取到的所有节点执行 TCP 可达性检测。UDP-only 协议会被标记为“未验证”。</p></div>
        <button class="btn btn-primary" data-action="check-all" type="button">${ICONS.pulse} 重新检测全部</button>
      </div>
      <div class="health-toolbar">
        <label class="search">
          ${ICONS.search}
          <input type="text" data-health-search placeholder="搜索节点、服务器、来源或协议" value="${esc(filter.q)}" autocomplete="off">
        </label>
        <select data-health-source aria-label="按订阅源筛选">
          <option value="">全部订阅源</option>
          ${sources.map((source) => `<option value="${esc(source.id)}" ${filter.source_id === source.id ? "selected" : ""}>${esc(source.name)}</option>`).join("")}
        </select>
        <div class="segmented" role="group" aria-label="按状态筛选">${statusButtons}</div>
      </div>
      <div id="health-dynamic">${healthDynamicTemplate()}</div>`;
  }

  function renderHealthDynamic() {
    const target = $("#health-dynamic");
    if (target) target.innerHTML = healthDynamicTemplate();
  }

  function worldMapTemplate(countries) {
    const points = (countries || [])
      .filter((country) => COUNTRY_COORDS[country.code] && country.alive > 0)
      .map((country) => {
        const [lat, lon] = COUNTRY_COORDS[country.code];
        const x = ((lon + 180) / 360) * 1000;
        const y = ((90 - lat) / 180) * 500;
        const latency = Number(country.avg_latency_ms || 0);
        const color = latency > 0
          ? latency <= 120 ? "#46e3b1" : latency <= 300 ? "#7fa8ff" : latency <= 600 ? "#f5b95f" : "#ff7285"
          : "#8798ad";
        const radius = Math.min(16, 4.5 + Math.sqrt(country.alive) * 3);
        return `<circle class="world-dot" cx="${x.toFixed(1)}" cy="${y.toFixed(1)}" r="${radius.toFixed(1)}" fill="${color}" data-action="filter-country" data-code="${esc(country.code)}">
          <title>${esc(country.flag || "🌐")} ${esc(country.name)} · ${country.alive}/${country.total} 可用${latency ? ` · ${latency}ms` : ""}</title>
        </circle>`;
      }).join("");
    if (!points) {
      return "";
    }
    return `
      <div class="world-map-card">
        <div class="world-map-head">
          <div><h3>世界地图雷达</h3><p>示意地图：按地区打点，颜色表示平均延迟；点一下可以筛选节点。</p></div>
          <span class="badge blue">${(countries || []).filter((country) => country.alive > 0).length} 个地区</span>
        </div>
        <div class="world-map-stage">
          <svg class="world-map" viewBox="0 0 1000 500" role="img" aria-label="节点地区与延迟分布">
            <defs>
              <radialGradient id="world-glow" cx="50%" cy="50%" r="50%">
                <stop offset="0%" stop-color="#46e3b1" stop-opacity=".18"/>
                <stop offset="100%" stop-color="#46e3b1" stop-opacity="0"/>
              </radialGradient>
              <pattern id="world-dots" width="7" height="7" patternUnits="userSpaceOnUse">
                <circle cx="1.2" cy="1.2" r=".75" fill="rgba(127,168,255,.22)"/>
              </pattern>
            </defs>
            <rect width="1000" height="500" fill="url(#world-glow)"/>
            <g class="world-grid">
              ${Array.from({ length: 9 }, (_, index) => `<line x1="${(index + 1) * 100}" y1="0" x2="${(index + 1) * 100}" y2="500"/>`).join("")}
              ${Array.from({ length: 4 }, (_, index) => `<line x1="0" y1="${(index + 1) * 100}" x2="1000" y2="${(index + 1) * 100}"/>`).join("")}
            </g>
            <g class="world-land" fill="url(#world-dots)">
              <path d="M120 105 L165 78 L235 82 L275 105 L300 150 L285 195 L250 220 L235 260 L200 245 L175 210 L150 165 Z"/>
              <path d="M230 270 L280 278 L305 320 L315 360 L295 420 L270 455 L250 430 L235 370 L215 325 Z"/>
              <path d="M300 55 L350 48 L370 80 L350 110 L315 105 Z"/>
              <path d="M450 95 L500 78 L545 88 L560 120 L540 155 L505 170 L470 155 L445 130 Z"/>
              <path d="M465 180 L530 175 L565 210 L570 260 L545 325 L510 385 L485 360 L470 300 L450 245 Z"/>
              <path d="M565 175 L625 170 L650 205 L635 255 L610 270 L585 235 L570 205 Z"/>
              <path d="M560 95 L650 65 L760 72 L835 105 L840 150 L805 190 L735 210 L680 195 L620 175 L580 145 Z"/>
              <path d="M710 215 L770 220 L810 255 L800 290 L750 300 L710 270 Z"/>
              <path d="M835 160 L848 150 L860 175 L850 195 L838 185 Z"/>
              <path d="M790 340 L850 325 L895 350 L900 390 L860 420 L810 405 L785 375 Z"/>
              <path d="M930 410 L945 400 L955 420 L940 435 Z"/>
            </g>
            <g class="world-points">${points}</g>
          </svg>
          <div class="world-map-legend">
            <span><i style="background:#46e3b1"></i>≤120ms</span>
            <span><i style="background:#7fa8ff"></i>≤300ms</span>
            <span><i style="background:#f5b95f"></i>≤600ms</span>
            <span><i style="background:#ff7285"></i>&gt;600ms</span>
          </div>
        </div>
      </div>`;
  }

  function healthDynamicTemplate() {
    if (state.nodesLoading && !state.nodeInventory) {
      return `<div class="loading-panel" style="min-height:280px"><span class="spinner"></span><p>正在读取节点矩阵…</p></div>`;
    }
    const inventory = state.nodeInventory;
    if (!inventory) {
      return `<div class="empty-state" style="margin-top:12px"><span class="empty-icon">${ICONS.pulse}</span><h3>节点矩阵为空</h3><p>添加订阅源并等待首次拉取完成，或先运行一次健康检测。</p><button class="btn btn-primary" data-action="refresh-all" type="button">拉取全部订阅</button></div>`;
    }
    const countries = inventory.countries || [];
    const chips = countries.map((country) => `
      <button class="chip ${state.nodeFilter.country === country.code ? "is-active" : ""}" data-action="filter-country" data-code="${esc(country.code)}" type="button">
        ${esc(country.flag || "🌐")} ${esc(country.name)} <b>${country.alive}/${country.total}</b>
      </button>`).join("");
    return `
      ${worldMapTemplate(countries)}
      <div class="health-summary">
        <div><small>全部节点</small><b>${inventory.total}</b></div>
        <div class="good"><small>可用</small><b>${inventory.alive}</b></div>
        <div class="bad"><small>不可用</small><b>${inventory.dead}</b></div>
        <div class="warn"><small>未验证</small><b>${inventory.unverified}</b></div>
        <div><small>待检测</small><b>${inventory.pending}</b></div>
      </div>
      <div class="country-strip">
        <button class="chip ${!state.nodeFilter.country ? "is-active" : ""}" data-action="filter-country" data-code="" type="button">全部地区 <b>${inventory.total}</b></button>
        ${chips}
      </div>
      <div class="node-table-wrap">
        ${nodeTable(inventory)}
      </div>
      <div class="table-footer">
        <span>显示 ${inventory.nodes.length} / ${inventory.matching} 个匹配节点${inventory.matching > inventory.nodes.length ? "（受显示上限约束）" : ""}</span>
        <span>${state.nodesLoading ? "正在更新…" : `读取于 ${relTime(inventory.generated_at)}`}
          ${inventory.matching > inventory.nodes.length ? `<button class="text-btn" data-action="load-more-nodes" type="button">加载更多</button>` : ""}
        </span>
      </div>`;
  }

  function sparkline(values) {
    if (!Array.isArray(values) || values.length < 2) return "";
    const width = 72;
    const height = 17;
    const max = Math.max(1, ...values.filter((value) => value >= 0));
    const step = (width - 4) / (values.length - 1);
    const points = values.map((value, index) => {
      const x = 2 + index * step;
      const y = value < 0 ? height - 2 : height - 2 - (Math.min(value, max) / max) * (height - 4);
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    }).join(" ");
    return `<svg class="sparkline" viewBox="0 0 ${width} ${height}" aria-hidden="true"><polyline points="${points}"/></svg>`;
  }

  function nodeTable(inventory) {
    if (!inventory.nodes.length) {
      return `<div class="table-empty">没有匹配的节点。尝试清空搜索或切换筛选条件。</div>`;
    }
    return `
      <table class="node-table">
        <thead><tr><th>状态</th><th>节点</th><th>地区</th><th>来源</th><th>协议</th><th>服务器</th><th>延迟</th><th>质量</th><th>检测时间</th></tr></thead>
        <tbody>
          ${inventory.nodes.map((node) => {
            const status = node.alive ? "alive" : node.unverified ? "unverified" : node.checked_at ? "dead" : "pending";
            const latency = node.latency_ms ? `${node.latency_ms} ms` : "—";
            const latencyClass = node.latency_ms && node.latency_ms < 200 ? "good" : node.latency_ms < 600 ? "mid" : "bad";
            const success = node.checked_at ? `${Math.round((node.success_rate ?? (node.alive ? 1 : 0)) * 100)}%` : "—";
            const qualityTitle = node.checks ? `${node.checks} 次探测 · P50 ${node.p50_ms || "—"}ms · P95 ${node.p95_ms || "—"}ms` : "暂无历史样本";
            return `<tr>
              <td>${statusBadge(status, STATUS_LABELS)}</td>
              <td><span class="node-name"><span>${esc(node.name)}</span></span>${node.error ? `<span class="node-sub" title="${esc(node.error)}">${esc(truncate(node.error, 36))}</span>` : ""}</td>
              <td>${esc(node.country.flag || "🌐")} ${esc(node.country.name)}</td>
              <td title="${esc(node.source_name)}">${esc(truncate(node.source_name, 16))}</td>
              <td class="mono">${esc(node.type)}</td>
              <td class="mono">${esc(node.server)}:${node.port}</td>
              <td class="latency ${node.alive ? latencyClass : ""}">${latency}</td>
              <td class="node-quality" title="${esc(qualityTitle)}">
                <span>${success}</span>
                ${node.p50_ms ? `<small>P50 ${node.p50_ms}ms · P95 ${node.p95_ms || "—"}ms</small>` : ""}
                ${sparkline(node.spark)}
              </td>
              <td>${node.checked_at ? esc(relTime(node.checked_at)) : "—"}</td>
            </tr>`;
          }).join("")}
        </tbody>
      </table>`;
  }

  function emptyInline(title, description, action, label) {
    return `
      <div style="padding:22px 4px;text-align:center">
        <p style="margin:0 0 5px;color:var(--text);font-size:12px;font-weight:600">${esc(title)}</p>
        <p style="margin:0 0 13px;color:var(--muted-2);font-size:10.5px">${esc(description)}</p>
        <button class="btn btn-small btn-soft" data-action="${esc(action)}" type="button">${esc(label)}</button>
      </div>`;
  }

  function statusBadge(status, labels) {
    const label = labels[status] || STATUS_LABELS[status] || status || "未知";
    return `<span class="badge ${esc(status)}"><span class="status-dot"></span>${esc(label)}</span>`;
  }

  /* ---------------- modal forms ---------------- */

  function openSourceModal(source) {
    const editing = Boolean(source);
    const isFile = source?.kind === "file";
    const headers = source?.headers && Object.keys(source.headers).length ? JSON.stringify(source.headers, null, 2) : "";
    const policy = source?.refresh_policy || "interval";
    const enabled = source ? source.enabled : true;
    const maxBodyMB = Number(state.data?.settings?.max_body_mb || 20);
    const html = `
      <div class="modal-head">
        <div><h2>${editing ? "编辑订阅源" : "添加订阅源"}</h2><p>${editing ? (isFile ? "本地文件订阅不会自动刷新，可重新上传文件更新节点。" : "保存后可按需立即拉取最新节点。") : "支持 Clash / Mihomo 订阅地址，也可以直接导入订阅文件。"}</p></div>
        <button class="icon-btn modal-close" data-action="close-modal" type="button" aria-label="关闭">${ICONS.close}</button>
      </div>
      <form id="source-form">
        <div class="modal-body">
          <div class="form-grid">
            ${editing ? "" : `<div class="span-2"><div class="segmented" role="group" aria-label="导入方式">
              <button type="button" data-source-mode="url">订阅地址</button>
              <button type="button" data-source-mode="file">导入文件</button>
            </div></div>`}
            <div class="span-2" data-mode-panel="url">
              <div class="form-grid">
                <label class="field span-2"><span>订阅地址 *</span><input name="url" type="text" required spellcheck="false" placeholder="https://example.com/api/v1/client/subscribe?token=..." value="${escAttr(source?.url || "")}"><small>地址含 token 时请妥善保管；数据仅存放在本机 data 目录。</small></label>
                <label class="field"><span>刷新策略</span>
                  <select name="refresh_policy">
                    <option value="interval" ${policy === "interval" ? "selected" : ""}>固定间隔</option>
                    <option value="daily" ${policy === "daily" ? "selected" : ""}>每日定时</option>
                    <option value="on_demand" ${policy === "on_demand" ? "selected" : ""}>按需刷新（订阅被读取时）</option>
                    <option value="manual" ${policy === "manual" ? "selected" : ""}>仅手动刷新</option>
                  </select>
                </label>
                <label class="field" data-policy-field="interval"><span>刷新间隔（分钟）</span><input name="interval_minutes" type="number" min="1" max="10080" value="${source?.interval_minutes || 60}"><small>建议 30–360 分钟；失败后自动退避重试。</small></label>
                <label class="field" data-policy-field="daily"><span>每日刷新时间</span><input name="daily_at" type="time" value="${escAttr(source?.daily_at || "04:00")}"><small>使用服务端配置的时区。</small></label>
                <details class="advanced span-2">
                  <summary>高级：拉取代理与自定义请求头</summary>
                  <label class="field"><span>拉取代理（可选）</span><input name="proxy" type="text" spellcheck="false" placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080" value="${escAttr(source?.proxy || "")}"><small>仅用于 ClashRev 拉取该订阅，不会写入生成的客户端配置。支持 http/https/socks5/socks5h；留空时使用系统环境变量中的 HTTP_PROXY / HTTPS_PROXY。</small></label>
                  <label class="field"><span>Headers JSON</span><textarea name="headers" spellcheck="false" placeholder='{"User-Agent": "ClashforWindows/0.20.39"}'>${esc(headers)}</textarea><small>部分机场按 User-Agent 返回不同格式：403 时可尝试 <code>mihomo/1.18.0</code> 或 <code>clash-verge/v2.2.3</code>。Host、Content-Length 等请求头会被忽略。</small></label>
                </details>
              </div>
            </div>
            <div class="span-2" data-mode-panel="file">
              ${isFile ? `<div class="form-note" style="margin-bottom:12px">当前文件：<b>${esc(source.file_name || "未记录文件名")}</b> · ${source.proxy_count || 0} 个节点。选择新文件可在保存时替换节点快照。</div>` : ""}
              <label class="field"><span>${isFile ? "替换订阅文件（可选）" : "订阅文件 *"}</span><input name="file" type="file" accept=".yaml,.yml,.txt,.json,.conf"><small>支持 Clash / Mihomo YAML（含 base64 包裹的 YAML），最大 ${maxBodyMB} MiB。文件只在本机解析，节点凭据不会写入日志。</small></label>
            </div>
            <label class="field span-2"><span>名称</span><input name="name" type="text" maxlength="80" placeholder="例如：主用机场" value="${escAttr(source?.name || "")}"><small>${isFile ? "留空时保留原名称。" : "留空时使用域名；导入文件时使用文件名。"}</small></label>
            <div class="span-2 switch-row">
              <div class="switch-copy"><strong>启用订阅源</strong><small>关闭后该源不会出现在输出配置中；已生成的订阅地址保持有效。</small></div>
              <label class="switch"><input name="enabled" type="checkbox" ${enabled ? "checked" : ""}><span></span></label>
            </div>
          </div>
          <p class="form-error" data-form-error></p>
        </div>
        <div class="modal-foot">
          <button class="btn btn-ghost" data-action="close-modal" type="button">取消</button>
          <button class="btn btn-primary" type="submit" data-submit>${editing ? "保存修改" : "添加并拉取"}</button>
        </div>
      </form>`;
    openModal(html);
    const form = $("#source-form");
    let mode = isFile ? "file" : "url";
    const syncPolicy = () => {
      const value = form.elements.refresh_policy.value;
      $$("[data-policy-field]", form).forEach((field) => {
        field.style.display = field.dataset.policyField === value ? "" : "none";
      });
    };
    const setMode = (next) => {
      mode = next;
      $$("[data-source-mode]", form).forEach((button) => {
        button.classList.toggle("is-active", button.dataset.sourceMode === mode);
      });
      $$("[data-mode-panel]", form).forEach((panel) => {
        panel.hidden = panel.dataset.modePanel !== mode;
      });
      if (form.elements.url) form.elements.url.required = mode === "url";
      if (form.elements.file) form.elements.file.required = mode === "file" && !editing;
      if (!editing) {
        const submit = $("[data-submit]", form);
        if (submit) submit.textContent = mode === "file" ? "导入文件" : "添加并拉取";
      }
      syncPolicy();
    };
    $$("[data-source-mode]", form).forEach((button) => {
      button.addEventListener("click", () => setMode(button.dataset.sourceMode));
    });
    form.elements.refresh_policy.addEventListener("change", syncPolicy);
    setMode(mode);
    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      const error = $("[data-form-error]", form);
      error.textContent = "";
      const submit = $("[data-submit]", form);

      if (mode === "file") {
        const file = form.elements.file.files?.[0] || null;
        if (!file && !isFile) {
          error.textContent = "请选择要导入的订阅文件。";
          return;
        }
        let content = "";
        if (file) {
          if (file.size > maxBodyMB * 1024 * 1024) {
            error.textContent = `文件超过 ${maxBodyMB} MiB 限制。`;
            return;
          }
          try {
            content = await file.text();
          } catch {
            error.textContent = "读取文件失败，请重试。";
            return;
          }
        }
        const payload = {
          name: form.elements.name.value.trim(),
          enabled: form.elements.enabled.checked,
        };
        if (file) {
          payload.filename = file.name;
          payload.content = content;
        }
        setBusy(submit, true, editing ? "保存中…" : "导入中…");
        try {
          if (editing) {
            if (file) await api(`/api/sources/${encodeURIComponent(source.id)}/file`, { method: "POST", body: payload });
            else await api(`/api/sources/${encodeURIComponent(source.id)}`, { method: "PUT", body: payload });
          } else {
            await api("/api/sources/import", { method: "POST", body: payload });
          }
          closeModal();
          toast(editing ? (file ? "订阅文件已更新" : "订阅源已更新") : "订阅文件已导入，正在后台检测节点");
          await loadData({ silent: false });
          scheduleDataRefresh([1800, 6000, 14000]);
        } catch (saveError) {
          error.textContent = saveError.message;
          if (saveError instanceof UnauthorizedError) handleUnauthorized();
        } finally {
          setBusy(submit, false);
        }
        return;
      }

      let headersObject = {};
      const headersText = form.elements.headers.value.trim();
      if (headersText) {
        try {
          const parsed = JSON.parse(headersText);
          if (!parsed || Array.isArray(parsed) || typeof parsed !== "object") throw new Error("必须是 JSON 对象");
          for (const [key, value] of Object.entries(parsed)) {
            if (typeof value !== "string") throw new Error(`请求头 ${key} 的值必须是字符串`);
            headersObject[key] = value;
          }
        } catch (parseError) {
          error.textContent = `请求头 JSON 无效：${parseError.message}`;
          return;
        }
      }
      const payload = {
        name: form.elements.name.value.trim(),
        url: form.elements.url.value.trim(),
        enabled: form.elements.enabled.checked,
        refresh_policy: form.elements.refresh_policy.value,
        interval_minutes: Number(form.elements.interval_minutes.value || 60),
        daily_at: form.elements.daily_at.value || "04:00",
        headers: headersObject,
        proxy: form.elements.proxy.value.trim(),
      };
      if (!/^https?:\/\//i.test(payload.url)) {
        error.textContent = "订阅地址必须以 http:// 或 https:// 开头。";
        return;
      }
      setBusy(submit, true, editing ? "保存中…" : "添加中…");
      try {
        if (editing) await api(`/api/sources/${encodeURIComponent(source.id)}`, { method: "PUT", body: payload });
        else await api("/api/sources", { method: "POST", body: payload });
        closeModal();
        toast(editing ? "订阅源已更新" : "订阅源已添加，正在后台拉取");
        await loadData({ silent: false });
        scheduleDataRefresh([1800, 6000, 14000]);
      } catch (saveError) {
        error.textContent = saveError.message;
        if (saveError instanceof UnauthorizedError) handleUnauthorized();
      } finally {
        setBusy(submit, false);
      }
    });
    focusModal(mode === "file" ? "[name=file]" : "[name=url]");
  }

  function openBatchImportModal() {
    const maxBodyMB = Number(state.data?.settings?.max_body_mb || 20);
    const html = `
      <div class="modal-head">
        <div><h2>批量导入订阅源</h2><p>一次导入多个订阅文件、多条订阅地址，或恢复 ClashRev 备份。</p></div>
        <button class="icon-btn modal-close" data-action="close-modal" type="button" aria-label="关闭">${ICONS.close}</button>
      </div>
      <form id="batch-import-form">
        <div class="modal-body">
          <div class="segmented" role="group" aria-label="批量导入方式" style="margin-bottom:14px">
            <button type="button" data-batch-mode="files">订阅文件</button>
            <button type="button" data-batch-mode="urls">订阅地址</button>
            <button type="button" data-batch-mode="bundle">备份文件</button>
          </div>
          <div data-batch-panel="files">
            <label class="field"><span>选择订阅文件（可多选）</span><input name="batch-files" type="file" accept=".yaml,.yml,.txt,.json,.conf" multiple><small>每个文件创建一个订阅源；支持 Clash / Mihomo YAML（含 base64），单个文件最大 ${maxBodyMB} MiB。</small></label>
          </div>
          <div data-batch-panel="urls" hidden>
            <label class="field"><span>订阅地址（每行一条）</span><textarea name="batch-urls" spellcheck="false" placeholder="https://example.com/api/v1/client/subscribe?token=...&#10;主用机场 https://example.com/api/v1/client/subscribe?token=..."></textarea><small>每行一个地址，可写成“名称 地址”。以 # 开头的行会被忽略；已有或重复的地址会自动跳过。</small></label>
            <label class="field" style="margin-top:12px"><span>拉取代理（可选）</span><input name="batch-proxy" type="text" spellcheck="false" placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080"><small>对本次导入的所有订阅地址生效，仅用于服务端拉取，不会写入客户端配置。留空时使用系统环境变量中的 HTTP_PROXY / HTTPS_PROXY。</small></label>
          </div>
          <div data-batch-panel="bundle" hidden>
            <label class="field"><span>ClashRev 备份文件</span><input name="batch-bundle" type="file" accept=".json,application/json"><small>选择“导出全部”生成的 JSON。会恢复订阅地址、刷新策略和本地文件源的节点快照；备份包含订阅 token 与节点凭据，请妥善保管。</small></label>
          </div>
          <p class="form-error" data-form-error></p>
        </div>
        <div class="modal-foot">
          <button class="btn btn-ghost" data-action="close-modal" type="button">取消</button>
          <button class="btn btn-primary" type="submit" data-submit>导入文件</button>
        </div>
      </form>`;
    openModal(html);
    const form = $("#batch-import-form");
    let mode = "files";
    const setMode = (next) => {
      mode = next;
      $$("[data-batch-mode]", form).forEach((button) => {
        button.classList.toggle("is-active", button.dataset.batchMode === mode);
      });
      $$("[data-batch-panel]", form).forEach((panel) => {
        panel.hidden = panel.dataset.batchPanel !== mode;
      });
      const submit = $("[data-submit]", form);
      if (submit) submit.textContent = mode === "files" ? "导入文件" : mode === "urls" ? "导入地址" : "恢复备份";
    };
    $$("[data-batch-mode]", form).forEach((button) => {
      button.addEventListener("click", () => setMode(button.dataset.batchMode));
    });
    setMode(mode);

    const finish = async (message, type = "success") => {
      closeModal();
      await loadData({ silent: false });
      scheduleDataRefresh([1800, 6000, 14000]);
      toast(message, type);
    };

    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      const error = $("[data-form-error]", form);
      error.textContent = "";
      const submit = $("[data-submit]", form);

      try {
        if (mode === "files") {
          const files = Array.from(form.elements["batch-files"].files || []);
          if (!files.length) {
            error.textContent = "请选择至少一个订阅文件。";
            return;
          }
          let imported = 0;
          const failures = [];
          for (const [index, file] of files.entries()) {
            setBusy(submit, true, `导入中 ${index + 1}/${files.length}…`);
            try {
              if (file.size > maxBodyMB * 1024 * 1024) throw new Error(`超过 ${maxBodyMB} MiB 限制`);
              const content = await file.text();
              await api("/api/sources/import", { method: "POST", body: { filename: file.name, content } });
              imported++;
            } catch (fileError) {
              if (fileError instanceof UnauthorizedError) {
                handleUnauthorized();
                return;
              }
              failures.push(`${file.name}：${fileError.message}`);
            }
          }
          setBusy(submit, false);
          await finish(`已导入 ${imported} 个订阅文件${failures.length ? `，${failures.length} 个失败` : ""}`, failures.length ? "warn" : "success");
          if (failures.length) toast(failures[0], "error");
          return;
        }

        if (mode === "urls") {
          const lines = form.elements["batch-urls"].value.split("\n").map((line) => line.trim()).filter((line) => line && !line.startsWith("#"));
          if (!lines.length) {
            error.textContent = "请粘贴至少一条订阅地址。";
            return;
          }
          const existing = new Set(state.data.sources.filter((source) => source.kind !== "file").map((source) => source.url));
          const seen = new Set();
          const failures = [];
          const items = [];
          let skipped = 0;
          for (const line of lines) {
            const parts = line.split(/\s+/);
            let url = line;
            let name = "";
            if (parts.length > 1 && /^https?:\/\//i.test(parts[parts.length - 1])) {
              url = parts.pop();
              name = parts.join(" ");
            }
            if (!/^https?:\/\//i.test(url)) {
              failures.push(`地址无效：${truncate(line, 50)}`);
              continue;
            }
            if (existing.has(url) || seen.has(url)) {
              skipped++;
              continue;
            }
            seen.add(url);
            items.push({ url, name });
          }
          if (!items.length) {
            await finish(`没有需要导入的新地址${skipped ? `，已跳过 ${skipped} 条重复地址` : ""}${failures.length ? `，${failures.length} 条无效` : ""}`, failures.length ? "warn" : "success");
            if (failures.length) toast(failures[0], "error");
            return;
          }
          let imported = 0;
          for (const [index, item] of items.entries()) {
            setBusy(submit, true, `导入中 ${index + 1}/${items.length}…`);
            try {
              await api("/api/sources", {
                method: "POST",
                body: {
                  name: item.name,
                  url: item.url,
                  enabled: true,
                  refresh_policy: "interval",
                  interval_minutes: 60,
                  daily_at: "04:00",
                  headers: {},
                  proxy: form.elements["batch-proxy"].value.trim(),
                },
              });
              imported++;
            } catch (urlError) {
              if (urlError instanceof UnauthorizedError) {
                handleUnauthorized();
                return;
              }
              failures.push(`${truncate(item.url, 40)}：${urlError.message}`);
            }
          }
          setBusy(submit, false);
          await finish(`已导入 ${imported} 条订阅地址${skipped ? `，跳过 ${skipped} 条重复地址` : ""}${failures.length ? `，${failures.length} 条失败` : ""}`, failures.length ? "warn" : "success");
          if (failures.length) toast(failures[0], "error");
          return;
        }

        const bundleFile = form.elements["batch-bundle"].files?.[0];
        if (!bundleFile) {
          error.textContent = "请选择 ClashRev 导出的备份文件。";
          return;
        }
        let bundle;
        try {
          bundle = JSON.parse(await bundleFile.text());
        } catch {
          error.textContent = "备份文件不是有效的 JSON。";
          return;
        }
        if (!bundle || typeof bundle !== "object" || !Array.isArray(bundle.sources)) {
          error.textContent = "备份文件缺少 sources 列表。";
          return;
        }
        setBusy(submit, true, "恢复中…");
        const result = await api("/api/sources/import-bundle", { method: "POST", body: bundle });
        setBusy(submit, false);
        await finish(`备份已导入：新增 ${result.imported}，跳过 ${result.skipped}，失败 ${result.failed}`, result.failed ? "warn" : "success");
        if (result.errors?.length) toast(result.errors[0], "error");
      } catch (submitError) {
        error.textContent = submitError.message;
        if (submitError instanceof UnauthorizedError) handleUnauthorized();
      } finally {
        setBusy(submit, false);
      }
    });
  }

  function openProfileModal(profile) {
    const editing = Boolean(profile);
    const sources = state.data.sources;
    const selected = new Set(profile?.source_ids || sources.filter((source) => source.enabled).map((source) => source.id));
    const rules = (profile?.rules || []).join("\n");
    const placeholder = (state.data.settings.default_rules || []).join("\n");
    const groupMode = profile?.group_mode || "region";
    const groupBy = new Set(profile?.group_by ?? (groupMode === "global" ? [] : ["region"]));
    const groupType = profile?.group_type || (groupMode === "region_auto" ? "url-test" : "select");
    const customGroups = (profile?.custom_groups || []).map((group) => `${group.name}, ${group.pattern}`).join("\n");
    const onlyAlive = profile ? profile.only_alive : true;
    const allowUnverified = profile ? profile.allow_unverified : false;
    const enabled = profile ? profile.enabled : true;
    const html = `
      <div class="modal-head">
        <div><h2>${editing ? "编辑输出订阅" : "创建输出订阅"}</h2><p>生成一条稳定的 Clash 订阅地址，节点更新不影响客户端地址。</p></div>
        <button class="icon-btn modal-close" data-action="close-modal" type="button" aria-label="关闭">${ICONS.close}</button>
      </div>
      <form id="profile-form">
        <div class="modal-body">
          <div class="form-grid">
            <label class="field span-2"><span>配置名称 *</span><input name="name" type="text" maxlength="80" required placeholder="例如：日常使用 / 手机" value="${escAttr(profile?.name || "")}"></label>
            <div class="field span-2">
              <span>选择订阅源 *</span>
              <div class="source-checks">
                ${sources.length ? sources.map((source) => `
                  <label class="check-row ${source.enabled ? "" : "is-disabled"}">
                    <input type="checkbox" name="source_ids" value="${escAttr(source.id)}" ${selected.has(source.id) ? "checked" : ""} ${source.enabled ? "" : "disabled"}>
                    <span class="check-main"><strong>${esc(source.name)}</strong><small>${source.proxy_count || 0} 节点 · ${esc(SOURCE_STATUS_LABELS[source.status] || source.status)}${source.enabled ? "" : " · 已停用"}</small></span>
                    ${statusBadge(source.status, SOURCE_STATUS_LABELS)}
                  </label>`).join("") : `<p class="form-note">还没有订阅源，请先添加。</p>`}
              </div>
            </div>
            <div class="field span-2">
              <span>分组维度（可多选）</span>
              <div class="choice-grid">
                <label class="choice-card">
                  <input type="checkbox" name="group_by" value="region" ${groupBy.has("region") ? "checked" : ""}>
                  <span class="choice-copy"><strong>国家/地区</strong><small>每个地区一个组</small></span>
                </label>
                <label class="choice-card">
                  <input type="checkbox" name="group_by" value="source" ${groupBy.has("source") ? "checked" : ""}>
                  <span class="choice-copy"><strong>订阅来源</strong><small>按机场隔离节点</small></span>
                </label>
                <label class="choice-card">
                  <input type="checkbox" name="group_by" value="protocol" ${groupBy.has("protocol") ? "checked" : ""}>
                  <span class="choice-copy"><strong>节点协议</strong><small>SS / VMess / Hysteria2…</small></span>
                </label>
              </div>
              <small>可同时选择多个维度，每个维度各生成一组策略组；全部不选时只生成单节点池。</small>
            </div>
            <label class="field"><span>组内策略</span>
              <select name="group_type">
                <option value="select" ${groupType === "select" ? "selected" : ""}>手动选择（select）</option>
                <option value="url-test" ${groupType === "url-test" ? "selected" : ""}>自动测速（url-test）</option>
                <option value="fallback" ${groupType === "fallback" ? "selected" : ""}>故障转移（fallback）</option>
                <option value="load-balance" ${groupType === "load-balance" ? "selected" : ""}>负载均衡（load-balance）</option>
                <option value="smart" ${groupType === "smart" ? "selected" : ""}>智能选择（按稳定性排序的 fallback）</option>
              </select>
              <small>手动组适合固定出口；智能选择会按近 24 次探测的成功率、P50/P95 延迟和抖动排序，第一项优先，失效后自动落到下一项。</small>
            </label>
            <label class="field"><span>节点排序</span>
              <select name="sort">
                <option value="latency" ${(profile?.sort || "latency") === "latency" ? "selected" : ""}>延迟从低到高</option>
                <option value="name" ${profile?.sort === "name" ? "selected" : ""}>按节点名称</option>
                <option value="smart" ${profile?.sort === "smart" ? "selected" : ""}>智能质量排序（稳定性优先）</option>
              </select>
            </label>
            <div class="form-note span-2">组内按节点排序结果排列，第一项会成为客户端的默认节点。主选择组默认指向「🏠 本地网络」；需要走代理时，在客户端切换到「♻️ 自动选择」或任一子组。</div>
            <label class="field span-2"><span>自定义分组（可选）</span>
              <textarea name="custom_groups" spellcheck="false" placeholder="例如：&#10;流媒体, (?i)(netflix|disney|youtube)&#10;AI 服务, (?i)(chatgpt|openai|claude)">${esc(customGroups)}</textarea>
              <small>每行一条：<code>分组名称, 正则</code>。按顺序匹配节点名称，命中后加入该组，不影响其他维度；没有命中节点的组会自动跳过，最多 20 组。</small>
            </label>
            <label class="field"><span>包含节点正则（可选）</span><input name="include" type="text" spellcheck="false" placeholder="例如：(香港|HK|Hong Kong)" value="${escAttr(profile?.include || "")}"><small>只保留名称匹配的节点。</small></label>
            <label class="field"><span>排除节点正则（可选）</span><input name="exclude" type="text" spellcheck="false" placeholder="例如：(官网|流量|过期)" value="${escAttr(profile?.exclude || "")}"><small>在包含规则之后再排除。</small></label>
            <div class="span-2">
              <div class="switch-row">
                <div class="switch-copy"><strong>仅输出存活节点</strong><small>订阅被读取时对缓存过期的节点执行 TCP 探测，只把通过检测的节点写入配置。</small></div>
                <label class="switch"><input name="only_alive" type="checkbox" ${onlyAlive ? "checked" : ""}><span></span></label>
              </div>
              <div class="switch-row" data-unverified-row>
                <div class="switch-copy"><strong>包含未验证的 UDP 节点</strong><small>Hysteria2、TUIC、WireGuard 等 UDP 协议无法用 TCP 探测，开启后会把它们视作可用；这不能保证节点真实可用。</small></div>
                <label class="switch"><input name="allow_unverified" type="checkbox" ${allowUnverified ? "checked" : ""}><span></span></label>
              </div>
              <div class="switch-row">
                <div class="switch-copy"><strong>启用输出配置</strong><small>停用后订阅地址立即返回 404，但配置与 token 会保留。</small></div>
                <label class="switch"><input name="enabled" type="checkbox" ${enabled ? "checked" : ""}><span></span></label>
              </div>
            </div>
            <label class="field"><span>客户端更新间隔（小时）</span><input name="client_update_hours" type="number" min="1" max="720" value="${profile?.client_update_hours || 6}"><small>通过 Profile-Update-Interval 响应头告知客户端。</small></label>
            <div class="field"><span>规则</span><div class="form-note">留空使用内置规则。自定义时每行一条，MATCH 会由服务自动放到末尾。</div></div>
            <label class="field span-2"><span>自定义规则（可选）</span><textarea name="rules" spellcheck="false" placeholder="${escAttr(placeholder)}">${esc(rules)}</textarea><small>支持 Clash 规则语法，例如 DOMAIN-SUFFIX,google.com,🚀 节点选择。</small></label>
          </div>
          <p class="form-error" data-form-error></p>
        </div>
        <div class="modal-foot">
          <button class="btn btn-ghost" data-action="close-modal" type="button">取消</button>
          <button class="btn btn-primary" type="submit" data-submit>${editing ? "保存修改" : "创建输出地址"}</button>
        </div>
      </form>`;
    openModal(html);
    const form = $("#profile-form");
    const syncUnverified = () => {
      const row = $("[data-unverified-row]", form);
      row.style.opacity = form.elements.only_alive.checked ? "1" : ".45";
      form.elements.allow_unverified.disabled = !form.elements.only_alive.checked;
    };
    form.elements.only_alive.addEventListener("change", syncUnverified);
    syncUnverified();
    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      const error = $("[data-form-error]", form);
      error.textContent = "";
      const sourceIDs = $$("input[name=source_ids]:checked", form).map((input) => input.value);
      if (!sourceIDs.length) {
        error.textContent = "请至少选择一个订阅源。";
        return;
      }
      const rules = form.elements.rules.value.split("\n").map((rule) => rule.trim()).filter(Boolean);
      const customGroups = [];
      for (const raw of form.elements.custom_groups.value.split("\n")) {
        const line = raw.trim();
        if (!line) continue;
        const separator = line.indexOf(",");
        if (separator <= 0 || !line.slice(separator + 1).trim()) {
          error.textContent = `自定义分组格式错误：${line}（应为 名称, 正则）`;
          return;
        }
        customGroups.push({
          name: line.slice(0, separator).trim(),
          pattern: line.slice(separator + 1).trim(),
        });
      }
      if (customGroups.length > 20) {
        error.textContent = "自定义分组最多 20 组。";
        return;
      }
      const payload = {
        name: form.elements.name.value.trim(),
        enabled: form.elements.enabled.checked,
        source_ids: sourceIDs,
        include: form.elements.include.value.trim(),
        exclude: form.elements.exclude.value.trim(),
        group_by: $$("input[name=group_by]:checked", form).map((input) => input.value),
        group_type: form.elements.group_type.value,
        custom_groups: customGroups,
        only_alive: form.elements.only_alive.checked,
        allow_unverified: form.elements.allow_unverified.checked,
        sort: form.elements.sort.value,
        client_update_hours: Number(form.elements.client_update_hours.value || 6),
        rules,
      };
      const submit = $("[data-submit]", form);
      setBusy(submit, true, editing ? "保存中…" : "创建中…");
      try {
        if (editing) await api(`/api/profiles/${encodeURIComponent(profile.id)}`, { method: "PUT", body: payload });
        else await api("/api/profiles", { method: "POST", body: payload });
        closeModal();
        toast(editing ? "输出配置已更新" : "输出订阅已创建，可以复制地址导入 Clash");
        await loadData({ silent: false });
        if (!editing) switchTab("profiles");
      } catch (saveError) {
        error.textContent = saveError.message;
        if (saveError instanceof UnauthorizedError) handleUnauthorized();
      } finally {
        setBusy(submit, false);
      }
    });
    focusModal("[name=name]");
  }

  async function openPreview(profileID) {
    const profile = state.data.profiles.find((item) => item.id === profileID);
    const request = {
      id: profileID,
      tab: "overview",
      data: null,
      yaml: "",
      yamlLoading: false,
      yamlError: "",
      error: "",
      lab: {
        input: "",
        port: "443",
        network: "tcp",
        result: null,
        loading: false,
        error: "",
      },
    };
    state.preview = request;
    openModal(`
      <div class="modal-head">
        <div><h2>${esc(profile?.name || "配置预览")}</h2><p>实时生成结果 · 只读</p></div>
        <button class="icon-btn modal-close" data-action="close-modal" type="button" aria-label="关闭">${ICONS.close}</button>
      </div>
      <div class="modal-body">
        <div class="loading-panel" style="min-height:260px"><span class="spinner"></span><p>正在生成配置并检查节点…</p></div>
      </div>`, {
      wide: true,
      onClose: () => {
        if (state.preview === request) state.preview = null;
      },
    });
    try {
      const preview = await api(`/api/profiles/${encodeURIComponent(profileID)}/preview`);
      if (!state.modalOpen || state.preview !== request) return;
      request.data = preview;
      renderPreviewModal();
    } catch (error) {
      if (error instanceof UnauthorizedError) {
        handleUnauthorized();
        return;
      }
      if (!state.modalOpen || state.preview !== request) return;
      request.error = error.message;
      renderPreviewModal();
    }
  }

  function syncRuleLabField(element) {
    const request = state.preview;
    if (!request || !request.lab) return;
    if (element.name === "target") request.lab.input = element.value;
    else if (element.name === "port") request.lab.port = element.value;
    else if (element.name === "network") request.lab.network = element.value;
  }

  function ruleLabPanel(request) {
    const lab = request.lab;
    const result = lab.result;
    const examples = ["chatgpt.com", "1.1.1.1", "https://example.com/path"];
    const form = `
      <div class="rule-lab-intro">
        <div>
          <p class="eyebrow">RULE LAB</p>
          <h3>这条流量会走哪里？</h3>
          <p>输入域名、IP 或完整 URL，按当前生成的规则与策略组解析最终出口。只读取本地快照和健康缓存，不会发起网络请求。</p>
        </div>
        <span class="badge blue">离线模拟</span>
      </div>
      <div class="rule-lab-form">
        <label class="field rule-lab-target"><span>域名 / IP / URL</span>
          <input data-rule-input name="target" type="text" value="${escAttr(lab.input)}" placeholder="chatgpt.com 或 1.1.1.1" autocomplete="off" spellcheck="false">
        </label>
        <label class="field rule-lab-port"><span>端口</span>
          <input data-rule-input name="port" type="number" min="1" max="65535" value="${escAttr(lab.port)}">
        </label>
        <label class="field rule-lab-network"><span>协议</span>
          <select data-rule-input name="network">
            <option value="tcp" ${lab.network === "tcp" ? "selected" : ""}>TCP</option>
            <option value="udp" ${lab.network === "udp" ? "selected" : ""}>UDP</option>
          </select>
        </label>
        <button class="btn btn-primary rule-lab-submit" data-action="run-rule-lab" type="button" ${lab.loading ? "disabled" : ""}>${ICONS.play}${lab.loading ? "解析中…" : "模拟分流"}</button>
      </div>
      <p class="rule-lab-examples">快速试试：${examples.map((item) => `<button class="text-btn" data-action="fill-rule-lab" data-value="${escAttr(item)}" type="button">${esc(item)}</button>`).join("")}</p>`;
    if (lab.error) {
      return `${form}<div class="preview-note">${esc(lab.error)}</div>`;
    }
    if (lab.loading) {
      return `${form}<div class="loading-panel" style="min-height:180px"><span class="spinner"></span><p>正在沿规则链查找最终出口…</p></div>`;
    }
    if (!result) {
      return `${form}
        <div class="rule-lab-empty">
          <span class="empty-icon">${ICONS.pulse}</span>
          <div><strong>规则、策略组和节点已在本地准备就绪</strong><p>模拟不会真的连接目标站点，也不做 DNS 解析；GeoIP、GeoSite、规则集等依赖客户端数据的规则会被标记为“跳过”。</p></div>
        </div>`;
    }

    const matched = result.matched || {};
    const final = result.result || {};
    const query = result.query || {};
    const skipped = Number(result.skipped || 0);
    const kindLabels = { rule: "规则", group: "策略组", node: "节点", outbound: "出口" };
    const pathRows = (result.path || []).map((step, index) => {
      const kind = kindLabels[step.kind] || step.kind;
      const badgeClass = step.kind === "rule" ? "blue" : step.status === "alive" ? "ok" : step.status === "dead" ? "dead" : "";
      return `
        <div class="rule-step is-${escAttr(step.kind)}">
          <span class="rule-step-marker">${index + 1}</span>
          <div class="rule-step-body">
            <div class="rule-step-head">
              <span class="badge ${badgeClass}">${esc(kind)}</span>
              <strong>${esc(step.name)}</strong>
              ${step.type ? `<span class="badge">${esc(step.type)}</span>` : ""}
              ${step.status ? statusBadge(step.status, STATUS_LABELS) : ""}
              ${step.latency_ms ? `<small>${step.latency_ms}ms</small>` : ""}
            </div>
            ${step.detail ? `<p>${esc(step.detail)}</p>` : ""}
          </div>
        </div>`;
    }).join("");
    const ruleRows = (result.rules || []).map((rule) => {
      const statusLabel = rule.status === "matched" ? "命中" : rule.status === "skipped" ? "跳过" : rule.status === "after_match" ? "未执行" : "已检查";
      const statusClass = rule.status === "matched" ? "ok" : rule.status === "skipped" ? "warn" : "";
      return `
        <div class="rule-eval is-${escAttr(rule.status)}">
          <span class="rule-eval-index">${rule.index}</span>
          <code>${esc(rule.rule)}</code>
          <span class="badge ${statusClass}">${statusLabel}</span>
          ${rule.reason ? `<small>${esc(rule.reason)}</small>` : ""}
        </div>`;
    }).join("");

    return `${form}
      <div class="rule-lab-stats">
        <div class="rule-lab-verdict">
          <small>最终出口</small>
          <strong>${esc(final.name || "未知")}</strong>
          <span>${final.status ? statusBadge(final.status, STATUS_LABELS) : ""}${final.latency_ms ? `<small>${final.latency_ms}ms</small>` : ""}</span>
        </div>
        <div><small>输入</small><strong>${esc(query.host || "")}</strong><span>${esc(String(query.port || ""))} / ${esc((query.network || "tcp").toUpperCase())}</span></div>
        <div><small>命中规则</small><strong>#${matched.index ?? "—"}</strong><span>${esc(matched.type || "")}</span></div>
        <div><small>无法判定</small><strong>${skipped}</strong><span>条规则被跳过</span></div>
      </div>
      ${result.warnings?.length ? `<div class="preview-note">${result.warnings.map(esc).join("<br>")}</div>` : ""}
      <div class="rule-lab-section">
        <div class="rule-lab-section-head"><h4>分流路径</h4><small>规则 → 策略组 → 最终出口</small></div>
        <div class="rule-path">${pathRows}</div>
      </div>
      <details class="rule-list">
        <summary><span>全部 ${result.rules.length} 条规则</span><span class="badge ${skipped ? "warn" : ""}">${skipped} 条无法离线判定</span></summary>
        <div class="rule-list-body">${ruleRows}</div>
      </details>`;
  }

  async function runRuleLab() {
    const request = state.preview;
    if (!request || !request.data || request.lab.loading) return;
    const modal = $("#modal-root");
    const input = $("[data-rule-input][name=target]", modal);
    const portInput = $("[data-rule-input][name=port]", modal);
    const networkInput = $("[data-rule-input][name=network]", modal);
    request.lab.input = input?.value.trim() || "";
    request.lab.port = portInput?.value.trim() || "443";
    request.lab.network = networkInput?.value || "tcp";
    request.lab.result = null;
    request.lab.error = "";
    if (!request.lab.input) {
      request.lab.error = "请输入要模拟的域名、IP 或 URL。";
      renderPreviewModal();
      return;
    }
    const port = Number(request.lab.port);
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      request.lab.error = "端口必须是 1 到 65535 之间的整数。";
      renderPreviewModal();
      return;
    }
    request.lab.loading = true;
    renderPreviewModal();
    try {
      const result = await api(`/api/profiles/${encodeURIComponent(request.id)}/simulate`, {
        method: "POST",
        body: {
          input: request.lab.input,
          port,
          network: request.lab.network,
        },
      });
      if (state.preview !== request) return;
      request.lab.result = result;
    } catch (error) {
      if (state.preview !== request) return;
      if (error instanceof UnauthorizedError) {
        request.lab.loading = false;
        handleUnauthorized();
        return;
      }
      request.lab.error = error.message;
    } finally {
      if (state.preview === request) {
        request.lab.loading = false;
        renderPreviewModal();
      }
    }
  }

  function renderPreviewModal() {
    const request = state.preview;
    const modal = $("#modal-root .modal");
    if (!request || !modal) return;
    const profile = request.data?.profile || state.data.profiles.find((item) => item.id === request.id);
    const title = esc(profile?.name || "配置预览");
    const closeButton = `<button class="icon-btn modal-close" data-action="close-modal" type="button" aria-label="关闭">${ICONS.close}</button>`;
    if (request.error) {
      modal.innerHTML = `
        <div class="modal-head"><div><h2>${title}</h2><p>配置预览</p></div>${closeButton}</div>
        <div class="modal-body">
          <div class="empty-state" style="min-height:240px">
            <span class="empty-icon">${ICONS.alert}</span>
            <h3>预览失败</h3>
            <p>${esc(request.error)}</p>
            <button class="btn btn-primary" data-action="preview-profile" data-id="${esc(request.id)}" type="button">重试</button>
          </div>
        </div>
        <div class="modal-foot"><button class="btn" data-action="close-modal" type="button">关闭</button></div>`;
      return;
    }
    if (!request.data) {
      modal.innerHTML = `
        <div class="modal-head"><div><h2>${title}</h2><p>实时生成结果 · 只读</p></div>${closeButton}</div>
        <div class="modal-body"><div class="loading-panel" style="min-height:260px"><span class="spinner"></span><p>正在生成配置并检查节点…</p></div></div>`;
      return;
    }
    const preview = request.data;
    const groups = preview.groups || [];
    const groupRows = groups.map((group) => `
      <details class="group-row">
        <summary><span class="group-name">${esc(group.name)}</span>${group.dimension ? `<span class="badge blue">${esc(GROUP_BY_LABELS[group.dimension] || "自定义")}</span>` : ""}<span class="badge">${esc(group.type)}</span><span class="badge">${group.nodes.length} 节点</span></summary>
        <div class="group-nodes">${group.nodes.map((name) => `<span>${esc(name)}</span>`).join("")}</div>
      </details>`).join("");
    const nodes = (preview.nodes || []).slice(0, 240);
    const tabs = [
      ["overview", "节点概览"],
      ["rules", "规则实验室"],
      ["yaml", "YAML 配置"],
    ].map(([value, label]) => `<button class="${request.tab === value ? "is-active" : ""}" data-action="preview-tab" data-tab="${value}" type="button" role="tab" aria-selected="${request.tab === value}">${label}</button>`).join("");
    const overviewPanel = `
      <div class="preview-stats">
        <div><small>输出节点</small><b>${preview.nodes.length}</b></div>
        <div><small>源内匹配</small><b>${preview.total}</b></div>
        <div><small>覆盖地区</small><b>${preview.regions}</b></div>
        <div><small>策略组</small><b>${groups.length}</b></div>
      </div>
      ${preview.warnings?.length ? `<div class="preview-note">${preview.warnings.map(esc).join("<br>")}</div>` : ""}
      <div class="group-list">${groupRows || `<p class="form-note">暂无策略组。</p>`}</div>
      <div class="preview-node-list">
        ${nodes.length ? nodes.map((node) => `
          <div class="preview-node">
            ${statusBadge(node.alive ? "alive" : node.unverified ? "unverified" : node.checked_at ? "dead" : "pending", STATUS_LABELS)}
            <span>${esc(node.name)}</span>
            <small>${esc(node.country.flag || "🌐")} ${node.latency_ms ? `${node.latency_ms}ms` : ""}</small>
          </div>`).join("") : `<div class="table-empty">没有可输出的节点。</div>`}
      </div>
      ${preview.nodes.length > 240 ? `<p class="form-note" style="margin-top:10px">概览仅展示前 240 个节点，切换到“YAML 配置”可查看完整内容。</p>` : ""}`;
    let yamlPanel;
    if (request.yamlLoading) {
      yamlPanel = `<div class="loading-panel" style="min-height:260px"><span class="spinner"></span><p>正在生成完整 YAML…</p></div>`;
    } else if (request.yamlError) {
      yamlPanel = `
        <div class="empty-state" style="min-height:220px">
          <span class="empty-icon">${ICONS.alert}</span>
          <h3>YAML 加载失败</h3>
          <p>${esc(request.yamlError)}</p>
          <button class="btn btn-primary" data-action="preview-yaml-retry" type="button">重试</button>
        </div>`;
    } else if (!request.yaml) {
      yamlPanel = `<div class="loading-panel" style="min-height:260px"><span class="spinner"></span><p>正在生成完整 YAML…</p></div>`;
    } else {
      const lines = request.yaml.split("\n").length;
      yamlPanel = `
        <div class="yaml-panel">
          <div class="yaml-toolbar">
            <div class="yaml-meta">
              <span>${lines} 行</span>
              <span>${esc(fmtBytes(new Blob([request.yaml]).size))}</span>
              <span>与客户端读取到的订阅内容一致</span>
            </div>
            <button class="btn btn-small" data-action="copy-preview-yaml" type="button">${ICONS.copy} 复制 YAML</button>
          </div>
          <pre class="yaml-preview"><code>${esc(request.yaml)}</code></pre>
        </div>`;
    }
    const generatedHint = request.tab === "rules" ? "离线模拟，不修改配置" : "只读预览";
    modal.innerHTML = `
      <div class="modal-head">
        <div><h2>${title}</h2><p>生成于 ${esc(fmtDateTime(preview.generated_at))} · ${generatedHint}</p></div>
        ${closeButton}
      </div>
      <div class="modal-body">
        <div class="segmented preview-tabs" role="tablist">${tabs}</div>
        ${request.tab === "yaml" ? yamlPanel : request.tab === "rules" ? ruleLabPanel(request) : overviewPanel}
      </div>
      <div class="modal-foot">
        <span class="left"><button class="btn btn-ghost" data-action="download-profile" data-id="${esc(request.id)}" type="button">${ICONS.download} 下载 YAML</button></span>
        <button class="btn" data-action="close-modal" type="button">关闭</button>
        <button class="btn btn-primary" data-action="copy-profile" data-id="${esc(request.id)}" type="button">${ICONS.copy} 复制订阅地址</button>
      </div>`;
  }

  async function loadPreviewYAML() {
    const request = state.preview;
    if (!request || request.yamlLoading) return;
    request.yamlLoading = true;
    request.yamlError = "";
    renderPreviewModal();
    try {
      const text = await fetchConfigText(request.id);
      if (state.preview !== request) return;
      request.yaml = text;
    } catch (error) {
      if (state.preview !== request) return;
      if (error instanceof UnauthorizedError) {
        handleUnauthorized();
        return;
      }
      request.yamlError = error.message;
    } finally {
      if (state.preview === request) {
        request.yamlLoading = false;
        renderPreviewModal();
      }
    }
  }

  async function confirmDialog({ title, message, confirmLabel = "确认", danger = false }) {
    return new Promise((resolve) => {
      let settled = false;
      const finish = (value) => {
        if (settled) return;
        settled = true;
        closeModal();
        resolve(value);
      };
      openModal(`
        <div class="modal-head">
          <div><h2>${esc(title)}</h2><p>此操作需要确认</p></div>
          <button class="icon-btn modal-close" data-confirm="false" type="button" aria-label="关闭">${ICONS.close}</button>
        </div>
        <div class="modal-body"><p class="form-note" style="font-size:11.5px;line-height:1.7">${esc(message)}</p></div>
        <div class="modal-foot">
          <button class="btn btn-ghost" data-confirm="false" type="button">取消</button>
          <button class="btn ${danger ? "btn-danger" : "btn-primary"}" data-confirm="true" type="button">${esc(confirmLabel)}</button>
        </div>`, { small: true, onClose: () => finish(false) });
      $$("[data-confirm]", $("#modal-root")).forEach((button) => {
        button.addEventListener("click", () => finish(button.dataset.confirm === "true"));
      });
    });
  }

  function openModal(html, { wide = false, small = false, onClose = null } = {}) {
    state.modalOpen = true;
    state.modalOnClose = onClose;
    const size = wide ? "modal-wide" : small ? "modal-small" : "";
    $("#modal-root").innerHTML = `
      <div class="modal-backdrop" data-modal-backdrop>
        <div class="modal ${size}" role="dialog" aria-modal="true">${html}</div>
      </div>`;
    document.body.style.overflow = "hidden";
    const backdrop = $("[data-modal-backdrop]");
    backdrop.addEventListener("click", (event) => {
      if (event.target === backdrop) closeModal();
    });
  }

  function closeModal() {
    const callback = state.modalOnClose;
    state.modalOnClose = null;
    state.modalOpen = false;
    $("#modal-root").innerHTML = "";
    document.body.style.overflow = "";
    if (callback) callback();
  }

  function focusModal(selector) {
    requestAnimationFrame(() => {
      const element = $(selector, $("#modal-root"));
      if (element) element.focus();
    });
  }

  function setBusy(button, busy, text) {
    if (!button) return;
    if (busy) {
      button.dataset.originalText = button.innerHTML;
      button.disabled = true;
      button.textContent = text || "处理中…";
    } else {
      button.disabled = false;
      if (button.dataset.originalText) button.innerHTML = button.dataset.originalText;
    }
  }

  /* ---------------- actions ---------------- */

  async function handleActionClick(event) {
    const target = event.target.closest("[data-action]");
    if (!target) return;
    const action = target.dataset.action;
    const id = target.dataset.id;
    if (action === "close-modal") {
      closeModal();
      return;
    }
    if (action === "add-source") {
      openSourceModal(null);
      return;
    }
    if (action === "batch-import") {
      openBatchImportModal();
      return;
    }
    if (action === "export-sources") {
      await exportSources();
      return;
    }
    if (action === "add-profile") {
      if (!state.data.sources.length) {
        toast("请先添加一个订阅源", "warn");
        switchTab("sources");
        return;
      }
      openProfileModal(null);
      return;
    }
    if (action === "open-sources") {
      switchTab("sources");
      return;
    }
    if (action === "open-profiles") {
      switchTab("profiles");
      return;
    }
    if (action === "open-health") {
      switchTab("health");
      return;
    }
    if (action === "open-report") {
      switchTab("report");
      return;
    }
    if (action === "refresh-report") {
      await loadReport();
      return;
    }
    if (action === "retry") {
      boot();
      return;
    }
    if (action === "edit-source") {
      const source = state.data.sources.find((item) => item.id === id);
      if (source) openSourceModal(source);
      return;
    }
    if (action === "delete-source") {
      await deleteSource(id);
      return;
    }
    if (action === "refresh-source") {
      await refreshSource(id, target);
      return;
    }
    if (action === "check-source") {
      await checkSource(id, target);
      return;
    }
    if (action === "refresh-all") {
      await refreshAll();
      return;
    }
    if (action === "check-all") {
      await checkAll();
      return;
    }
    if (action === "edit-profile") {
      const profile = state.data.profiles.find((item) => item.id === id);
      if (profile) openProfileModal(profile);
      return;
    }
    if (action === "delete-profile") {
      await deleteProfile(id);
      return;
    }
    if (action === "preview-profile") {
      await openPreview(id);
      return;
    }
    if (action === "lucky-profile") {
      await openLucky(id);
      return;
    }
    if (action === "copy-lucky") {
      await copyText(target.dataset.url || "", {
        success: "今日幸运订阅地址已复制",
        failure: "复制失败，请手动选择地址",
      });
      return;
    }
    if (action === "open-lucky") {
      if (target.dataset.url) window.open(target.dataset.url, "_blank", "noopener");
      return;
    }
    if (action === "run-rule-lab") {
      await runRuleLab();
      return;
    }
    if (action === "fill-rule-lab") {
      const request = state.preview;
      if (!request) return;
      request.lab.input = target.dataset.value || "";
      request.lab.result = null;
      request.lab.error = "";
      renderPreviewModal();
      focusModal("[data-rule-input][name=target]");
      return;
    }
    if (action === "preview-tab") {
      const request = state.preview;
      const tab = target.dataset.tab;
      if (!request || !request.data || !tab || request.tab === tab) return;
      request.tab = tab;
      const modal = $("#modal-root .modal");
      if (modal) modal.scrollTop = 0;
      if (tab === "yaml" && !request.yaml && !request.yamlError) {
        await loadPreviewYAML();
      } else {
        renderPreviewModal();
      }
      return;
    }
    if (action === "preview-yaml-retry") {
      await loadPreviewYAML();
      return;
    }
    if (action === "copy-preview-yaml") {
      if (state.preview?.yaml) {
        await copyText(state.preview.yaml, {
          success: "YAML 已复制到剪贴板",
          failure: "复制失败，请手动选择 YAML 内容",
        });
      }
      return;
    }
    if (action === "refresh-profile") {
      await refreshProfile(id, target);
      return;
    }
    if (action === "copy-profile") {
      const profile = state.data.profiles.find((item) => item.id === id);
      if (profile) await copyText(subscriptionURL(profile));
      return;
    }
    if (action === "open-profile") {
      const profile = state.data.profiles.find((item) => item.id === id);
      if (profile) window.open(subscriptionURL(profile), "_blank", "noopener");
      return;
    }
    if (action === "download-profile") {
      await downloadConfig(id);
      return;
    }
    if (action === "rotate-profile") {
      await rotateProfile(id);
      return;
    }
    if (action === "filter-country") {
      state.nodeFilter.country = target.dataset.code || "";
      await loadNodes();
      renderHealthDynamic();
      return;
    }
    if (action === "load-more-nodes") {
      state.nodeFilter.limit = 2000;
      await loadNodes();
      return;
    }
  }

  async function deleteSource(id) {
    const source = state.data.sources.find((item) => item.id === id);
    if (!source) return;
    const confirmed = await confirmDialog({
      title: "删除订阅源？",
      message: `将删除「${source.name}」及其最近一次节点快照。若输出配置仍引用该源，需要先解除引用。`,
      confirmLabel: "删除订阅源",
      danger: true,
    });
    if (!confirmed) return;
    try {
      await api(`/api/sources/${encodeURIComponent(id)}`, { method: "DELETE" });
      toast("订阅源已删除");
      await loadData({ silent: false });
    } catch (error) {
      toast(error.message, "error");
    }
  }

  async function deleteProfile(id) {
    const profile = state.data.profiles.find((item) => item.id === id);
    if (!profile) return;
    const confirmed = await confirmDialog({
      title: "删除输出订阅？",
      message: `将删除「${profile.name}」。当前订阅地址会立即失效，客户端需要重新配置。`,
      confirmLabel: "删除输出订阅",
      danger: true,
    });
    if (!confirmed) return;
    try {
      await api(`/api/profiles/${encodeURIComponent(id)}`, { method: "DELETE" });
      toast("输出配置已删除，旧订阅地址已失效", "warn");
      await loadData({ silent: false });
    } catch (error) {
      toast(error.message, "error");
    }
  }

  async function rotateProfile(id) {
    const profile = state.data.profiles.find((item) => item.id === id);
    if (!profile) return;
    const confirmed = await confirmDialog({
      title: "轮换订阅 token？",
      message: `「${profile.name}」的旧订阅地址会立即失效，所有客户端都需要改用新地址。`,
      confirmLabel: "轮换 token",
      danger: true,
    });
    if (!confirmed) return;
    try {
      await api(`/api/profiles/${encodeURIComponent(id)}/rotate-token`, { method: "POST" });
      toast("token 已轮换，请复制新地址并更新客户端", "warn");
      await loadData({ silent: false });
    } catch (error) {
      toast(error.message, "error");
    }
  }

  async function refreshSource(id, button) {
    setBusy(button, true);
    try {
      await api(`/api/sources/${encodeURIComponent(id)}/refresh`, { method: "POST" });
      toast("订阅源已刷新");
      await loadData({ silent: false });
      scheduleDataRefresh([2500, 7000]);
    } catch (error) {
      if (error instanceof UnauthorizedError) handleUnauthorized();
      else toast(error.message, "error");
    } finally {
      setBusy(button, false);
    }
  }

  async function checkSource(id, button) {
    setBusy(button, true);
    try {
      const result = await api(`/api/sources/${encodeURIComponent(id)}/check`, { method: "POST" });
      toast(`已提交 ${result.queued} 个节点的检测任务`);
      scheduleDataRefresh([3000, 9000]);
    } catch (error) {
      if (error instanceof UnauthorizedError) handleUnauthorized();
      else toast(error.message, "error");
    } finally {
      setBusy(button, false);
    }
  }

  async function refreshAll() {
    if (state.refreshingAll) return;
    state.refreshingAll = true;
    toast("已提交全部订阅刷新任务");
    try {
      const result = await api("/api/sources/refresh-all", { method: "POST" });
      await loadData({ silent: true });
      toast(`已开始刷新 ${result.queued} 个订阅源`);
      scheduleDataRefresh([2500, 6000, 12000]);
    } catch (error) {
      if (error instanceof UnauthorizedError) handleUnauthorized();
      else toast(error.message, "error");
    } finally {
      state.refreshingAll = false;
    }
  }

  async function checkAll() {
    try {
      const result = await api("/api/health/check", { method: "POST" });
      toast(`已提交 ${result.queued} 个节点的健康检测`);
      scheduleDataRefresh([3000, 9000, 18000]);
    } catch (error) {
      if (error instanceof UnauthorizedError) handleUnauthorized();
      else toast(error.message, "error");
    }
  }

  async function refreshProfile(id, button) {
    setBusy(button, true);
    try {
      const result = await api(`/api/profiles/${encodeURIComponent(id)}/refresh`, { method: "POST" });
      toast(`已刷新 ${result.refreshed} 个源并更新存活节点`);
      await loadData({ silent: false });
    } catch (error) {
      if (error instanceof UnauthorizedError) handleUnauthorized();
      else toast(error.message, "error");
    } finally {
      setBusy(button, false);
    }
  }

  async function exportSources() {
    try {
      const headers = new Headers();
      if (state.adminToken) headers.set("X-Admin-Token", state.adminToken);
      const response = await fetch("/api/sources/export", { headers });
      if (response.status === 401) {
        handleUnauthorized();
        return;
      }
      if (!response.ok) throw new Error(`导出失败（HTTP ${response.status}）`);
      const blob = await response.blob();
      const disposition = response.headers.get("Content-Disposition") || "";
      const match = disposition.match(/filename\*=UTF-8''([^;]+)/i);
      const filename = match ? decodeURIComponent(match[1]) : "clashrev-sources.json";
      const url = URL.createObjectURL(blob);
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = filename;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
      toast("订阅源备份已下载，请妥善保管");
    } catch (error) {
      toast(error.message, "error");
    }
  }

  async function fetchConfigText(id) {
    const headers = new Headers();
    if (state.adminToken) headers.set("X-Admin-Token", state.adminToken);
    let response;
    try {
      response = await fetch(`/api/profiles/${encodeURIComponent(id)}/config`, { headers });
    } catch {
      throw new Error("无法连接本地服务，请确认 ClashRev 正在运行。");
    }
    if (response.status === 401) throw new UnauthorizedError("unauthorized");
    if (!response.ok) throw new Error(`生成 YAML 失败（HTTP ${response.status}）`);
    const text = await response.text();
    if (!text.trim()) throw new Error("服务端返回了空的 YAML");
    return text;
  }

  async function downloadConfig(id) {
    try {
      const headers = new Headers();
      if (state.adminToken) headers.set("X-Admin-Token", state.adminToken);
      const response = await fetch(`/api/profiles/${encodeURIComponent(id)}/config`, { headers });
      if (response.status === 401) {
        handleUnauthorized();
        return;
      }
      if (!response.ok) throw new Error(`下载失败（HTTP ${response.status}）`);
      const blob = await response.blob();
      const disposition = response.headers.get("Content-Disposition") || "";
      const match = disposition.match(/filename\*=UTF-8''([^;]+)/i);
      const filename = match ? decodeURIComponent(match[1]) : "clashrev.yaml";
      const url = URL.createObjectURL(blob);
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = filename;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
      toast("YAML 已下载");
    } catch (error) {
      toast(error.message, "error");
    }
  }

  /* ---------------- data / health ---------------- */

  async function loadNodes() {
    const seq = ++state.nodesSeq;
    state.nodesLoading = true;
    renderHealthDynamic();
    const query = new URLSearchParams();
    if (state.nodeFilter.q) query.set("q", state.nodeFilter.q);
    if (state.nodeFilter.source_id) query.set("source_id", state.nodeFilter.source_id);
    if (state.nodeFilter.country) query.set("country", state.nodeFilter.country);
    if (state.nodeFilter.status) query.set("status", state.nodeFilter.status);
    query.set("limit", String(state.nodeFilter.limit || 500));
    try {
      const inventory = await api(`/api/nodes?${query.toString()}`);
      if (seq !== state.nodesSeq) return;
      state.nodeInventory = inventory;
      state.nodesLoading = false;
      if (state.tab === "health") renderHealthDynamic();
    } catch (error) {
      if (error instanceof UnauthorizedError) {
        handleUnauthorized();
        return;
      }
      if (state.tab === "health") {
        const target = $("#health-dynamic");
        if (target) target.innerHTML = `<div class="empty-state" style="margin-top:12px"><span class="empty-icon">${ICONS.alert}</span><h3>读取节点失败</h3><p>${esc(error.message)}</p><button class="btn btn-primary" data-action="load-more-nodes" type="button">重试</button></div>`;
      }
    } finally {
      if (seq === state.nodesSeq) state.nodesLoading = false;
    }
  }

  async function loadCountrySnapshot() {
    if (state.countryLoading) return;
    state.countryLoading = true;
    try {
      const inventory = await api("/api/nodes?limit=1");
      const before = JSON.stringify(state.countrySnapshot?.countries || []);
      const after = JSON.stringify(inventory.countries || []);
      state.countrySnapshot = inventory;
      if (before !== after && state.tab === "dashboard" && !state.modalOpen) {
        renderApp();
      }
    } catch {
      // Dashboard falls back to an empty distribution hint.
    } finally {
      state.countryLoading = false;
    }
  }

  function scheduleDataRefresh(delays) {
    delays.forEach((delay) => window.setTimeout(() => {
      if (!state.modalOpen && !document.hidden) {
        loadData({ silent: true });
        if (state.tab === "health") loadNodes();
      }
    }, delay));
  }

  /* ---------------- login ---------------- */

  function showLogin(message) {
    $("#app").hidden = true;
    $("#login-screen").hidden = false;
    const error = $("#login-error");
    error.textContent = message || "";
    $("#login-token").value = "";
    requestAnimationFrame(() => $("#login-token").focus());
  }

  function hideLogin() {
    $("#login-screen").hidden = true;
    $("#app").hidden = false;
  }

  async function handleLogin(event) {
    event.preventDefault();
    const token = $("#login-token").value.trim();
    const button = $("#login-form button[type=submit]");
    const error = $("#login-error");
    if (!token) {
      error.textContent = "请输入管理令牌。";
      return;
    }
    state.adminToken = token;
    setBusy(button, true, "验证中…");
    try {
      await loadData({ silent: false });
      sessionStorage.setItem(STORAGE_KEY, token);
      hideLogin();
      toast("控制台已解锁");
    } catch (loginError) {
      state.adminToken = "";
      sessionStorage.removeItem(STORAGE_KEY);
      error.textContent = loginError instanceof UnauthorizedError ? "管理令牌不正确。" : loginError.message;
    } finally {
      setBusy(button, false);
    }
  }

  function handleUnauthorized() {
    state.adminToken = "";
    state.data = null;
    state.report = null;
    state.reportError = "";
    sessionStorage.removeItem(STORAGE_KEY);
    closeModal();
    showLogin("登录状态已失效，请重新输入管理令牌。");
  }

  function logout() {
    state.adminToken = "";
    state.data = null;
    state.nodeInventory = null;
    state.countrySnapshot = null;
    state.report = null;
    state.reportError = "";
    sessionStorage.removeItem(STORAGE_KEY);
    showLogin("");
  }

  /* ---------------- utils ---------------- */

  function subscriptionURL(profile) {
    const base = (state.data?.settings?.public_base_url || window.location.origin).replace(/\/$/, "");
    return base + profile.subscription_path;
  }

  async function copyText(text, { success = "已复制到剪贴板", failure = "复制失败，请手动选择订阅地址" } = {}) {
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(text);
      } else {
        const area = document.createElement("textarea");
        area.value = text;
        area.style.position = "fixed";
        area.style.opacity = "0";
        document.body.appendChild(area);
        area.select();
        document.execCommand("copy");
        area.remove();
      }
      toast(success);
    } catch {
      toast(failure, "error");
    }
  }

  function toast(message, type = "success") {
    const root = $("#toast-root");
    const element = document.createElement("div");
    element.className = `toast ${type}`;
    element.textContent = message;
    root.appendChild(element);
    window.setTimeout(() => {
      element.classList.add("leaving");
      window.setTimeout(() => element.remove(), 200);
    }, 4200);
  }

  function esc(value) {
    return String(value ?? "").replace(/[&<>"']/g, (character) => ({
      "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
    })[character]);
  }
  function escAttr(value) { return esc(value); }

  function truncate(value, length) {
    const text = String(value ?? "");
    return text.length > length ? text.slice(0, length) + "…" : text;
  }

  function fmtNumber(value) {
    return new Intl.NumberFormat("zh-CN").format(Number(value || 0));
  }

  function urlHost(raw) {
    try {
      const url = new URL(raw);
      return url.host;
    } catch {
      return "无效地址";
    }
  }

  function maskURL(raw) {
    try {
      const url = new URL(raw);
      const path = url.pathname.length > 20 ? `${url.pathname.slice(0, 17)}…` : url.pathname;
      const query = url.search ? "?••••" : "";
      return `${url.protocol}//${url.host}${path}${query}`;
    } catch {
      return raw;
    }
  }

  function relTime(value) {
    if (!value) return "—";
    const then = new Date(value).getTime();
    if (Number.isNaN(then)) return "—";
    const diff = then - Date.now();
    const abs = Math.abs(diff);
    const future = diff > 0;
    let text;
    if (abs < 45 * 1000) return future ? "即将" : "刚刚";
    if (abs < 3600 * 1000) text = `${Math.round(abs / 60000)} 分钟`;
    else if (abs < 86400 * 1000) text = `${Math.round(abs / 3600000)} 小时`;
    else text = `${Math.round(abs / 86400000)} 天`;
    return future ? `${text}后` : `${text}前`;
  }

  function fmtDateTime(value) {
    if (!value) return "—";
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return "—";
    return new Intl.DateTimeFormat("zh-CN", {
      month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false,
    }).format(date);
  }

  function expiryLabel(value) {
    if (!value) return "未提供";
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return "未提供";
    const days = (date.getTime() - Date.now()) / 86400000;
    let relative;
    if (days < 0) relative = "已过期";
    else if (days < 1) relative = "不足 1 天";
    else relative = `${Math.ceil(days)} 天后`;
    return `${fmtDateTime(value)} · ${relative}`;
  }

  function trafficLabel(info) {
    if (!info || !info.total || info.total <= 0) return "";
    const used = (info.upload || 0) + (info.download || 0);
    return `${fmtBytes(used)} / ${fmtBytes(info.total)}`;
  }

  function fmtBytes(bytes) {
    const value = Number(bytes || 0);
    if (!value) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    const power = Math.min(Math.floor(Math.log(value) / Math.log(1024)), units.length - 1);
    return `${(value / Math.pow(1024, power)).toFixed(power > 1 ? 2 : 1)} ${units[power]}`;
  }
})();

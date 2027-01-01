  // ---------- 版本公告 ----------
  //
  // 新版本第一次打开界面时弹一次，把「这次改了什么、哪些事目前还不支持」一次说清——
  // 不然很多用户根本不知道右上角面板只能转发模型、不能切后端。
  //
  // 公告分两份：
  //   1. 版本公告（ANNOUNCE_ID 变化时弹一次）：本次更新重点 + 使用边界，随版本更新；
  //   2. 适配公告（侧边栏常驻入口，长期有效）：适配的 WorkBuddy 客户端版本与下载地址，
  //      目前不变，不随版本号更新；版本公告里的同一段复用 annCompatLines() 这份内容。
  //
  // 关闭后写入 localStorage（按公告 ID 记），同一版本不再自动弹；侧边栏的
  // 「更新公告」按钮随时可以再次打开。公告内容更新时同步改 ANNOUNCE_ID。
  var ANNOUNCE_ID = "v1.29.0";
  var ANNOUNCE_SEEN_KEY = "wbmux.announcement.seen";
  var COMPAT_MODAL_ID = "compat-modal";

  function announceSeen() {
    try { return localStorage.getItem(ANNOUNCE_SEEN_KEY) === ANNOUNCE_ID; } catch (e) { return false; }
  }

  function markAnnounceSeen() {
    try { localStorage.setItem(ANNOUNCE_SEEN_KEY, ANNOUNCE_ID); } catch (e) {}
  }

  function annLink(text, url) {
    return el("a", {
      href: url,
      target: "_blank",
      rel: "noopener noreferrer",
      style: "color:var(--brand);text-decoration:none;word-break:break-all",
      text: text
    });
  }

  function annSection(title, lines) {
    var box = el("div", {
      style: "background:rgba(0,0,0,0.22);border:1px solid rgba(255,255,255,0.08);border-radius:8px;padding:12px 14px"
    });
    box.appendChild(el("div", {
      style: "font-size:12.5px;font-weight:600;color:var(--ink-1);margin-bottom:6px",
      text: title
    }));
    (lines || []).forEach(function (line) {
      var row = el("div", {
        style: "font-size:12px;line-height:1.65;color:var(--ink-2);margin-top:3px"
      });
      if (Array.isArray(line)) {
        line.forEach(function (part) {
          row.appendChild(typeof part === "string" ? document.createTextNode(part) : part);
        });
      } else {
        row.appendChild(typeof line === "string" ? document.createTextNode(line) : line);
      }
      box.appendChild(row);
    });
    return box;
  }

  // 适配公告的内容：长期有效，只在适配的客户端版本 / 下载地址变化时改这里。
  function annCompatLines() {
    return [
      ["推荐 / 已验证：", el("b", { text: "WorkBuddy 5.13.2" }), "（版本化安装布局，启动、进程管理与右上角面板均已适配）"],
      ["回退可用：", el("b", { text: "5.8.x" })],
      ["5.14+ 暂不适配：官方剥离了调试端口，右上角面板无法注入，建议停留在 5.13.2（wbmux 可代为阻止自动更新）"],
      ["WorkBuddy 官方历史版本下载页（推荐，国内直连快）：", annLink("https://www.codebuddy.cn/docs/workbuddy/Download-History", "https://www.codebuddy.cn/docs/workbuddy/Download-History")],
      ["5.13.2 Windows 64 位官方直链（腾讯云 COS，447.6 MB）：", annLink("https://acc-1258344699.cos.ap-guangzhou.myqcloud.com/workbuddy/saas/win32-x64-user/WorkBuddy-win32-x64-user-5.13.2.46730741-396a5079.exe", "https://acc-1258344699.cos.ap-guangzhou.myqcloud.com/workbuddy/saas/win32-x64-user/WorkBuddy-win32-x64-user-5.13.2.46730741-396a5079.exe")],
      ["WorkBuddy 官网最新版：", annLink("https://www.workbuddy.cn/", "https://www.workbuddy.cn/")],
      ["wbmux 最新版下载：", annLink("https://github.com/HMuSeaB/wbmux/releases", "https://github.com/HMuSeaB/wbmux/releases")],
      ["GitHub 较慢时的备用包（5.13.2 / 5.8.3 实测安装包，v1.26.0 Release 附件）：", annLink("https://github.com/HMuSeaB/wbmux/releases/tag/v1.26.0", "https://github.com/HMuSeaB/wbmux/releases/tag/v1.26.0")]
    ];
  }

  function closeCompatModal() {
    var overlay = document.getElementById(COMPAT_MODAL_ID);
    if (!overlay) return;
    overlay.classList.remove("open");
    setTimeout(function () { overlay.remove(); }, 180);
  }

  // 侧边栏「适配公告」：长期有效的独立弹窗，不受"已读"限制，也不写 localStorage。
  function renderCompatModal() {
    var existing = document.getElementById(COMPAT_MODAL_ID);
    if (existing) {
      existing.classList.add("open");
      return;
    }
    var overlay = el("div", { class: "modal-overlay open", id: COMPAT_MODAL_ID });
    var closeBtn = el("button", {
      class: "modal-close",
      title: "关闭公告",
      html: '<svg class="ico ico-sm"><use href="#i-x"/></svg>'
    });
    closeBtn.addEventListener("click", closeCompatModal);
    var head = el("div", { class: "modal-head" }, [
      el("div", { class: "modal-title" }, ["📌 wbmux 适配公告（长期有效）"]),
      closeBtn
    ]);
    var body = el("div", { class: "modal-body", style: "gap:12px" });
    body.appendChild(annSection("目前适配的 WorkBuddy 客户端版本", annCompatLines()));
    body.appendChild(annSection("说明", [
      ["这份公告长期有效，只在适配的客户端版本或下载地址变化时更新；本次版本改了什么，请看侧边栏「更新公告」"]
    ]));
    var foot = el("div", { class: "modal-foot", style: "justify-content:space-between;align-items:center" });
    foot.appendChild(el("span", {
      class: "hint",
      style: "margin:0",
      text: "可随时在侧边栏「适配公告」再次查看"
    }));
    var okBtn = el("button", { class: "primary", text: "我知道了" });
    okBtn.addEventListener("click", closeCompatModal);
    foot.appendChild(okBtn);
    var card = el("div", { class: "modal-card", style: "max-width:640px" }, [head, body, foot]);
    overlay.appendChild(card);
    overlay.addEventListener("click", function (ev) {
      if (ev.target === overlay) closeCompatModal();
    });
    document.body.appendChild(overlay);
  }

  function closeAnnounceModal(markSeen) {
    var overlay = document.getElementById("announce-modal");
    if (!overlay) return;
    if (markSeen) markAnnounceSeen();
    overlay.classList.remove("open");
    setTimeout(function () { overlay.remove(); }, 180);
  }

  function renderAnnouncementModal() {
    var existing = document.getElementById("announce-modal");
    if (existing) {
      existing.classList.add("open");
      return;
    }

    var overlay = el("div", { class: "modal-overlay open", id: "announce-modal" });
    var closeBtn = el("button", {
      class: "modal-close",
      title: "关闭公告",
      html: '<svg class="ico ico-sm"><use href="#i-x"/></svg>'
    });
    closeBtn.addEventListener("click", function () { closeAnnounceModal(true); });

    var head = el("div", { class: "modal-head" }, [
      el("div", { class: "modal-title" }, ["📢 wbmux 更新公告"]),
      closeBtn
    ]);

    var body = el("div", { class: "modal-body", style: "gap:12px" });

    // 1. 适配的客户端版本与下载地址（与侧边栏「适配公告」共用同一份长期内容）
    body.appendChild(annSection("① 目前适配的 WorkBuddy 客户端版本（长期公告）", annCompatLines()));

    // 2. 本次更新重点
    body.appendChild(annSection("② 近期功能更新", [
      ["印谱入口（新增，默认关闭）：在 ~/.wbmux/config.json 配置 promptcDir 后，客户端右上角额外出现「印谱」胶囊，点击直接打开 prompt-compiler 面板；wbmux 会自动托管 promptc serve，不配置时零变化"],
      ["额度一致：账号额度页点「刷新」后小面板同步最新额度与赠送卡；额度条改为按已用占比绘制，与「已用 / 总额」标签一致"],
      ["数据库脚本环境：会话迁移与数据导入的 SQLite 子进程改用系统环境（macOS / Linux 保留用户环境），不再受宿主会话变量干扰"],
      ["记忆库（新增）：把本机 WorkBuddy（国内 / 国际）与 Claude Code 的会话日志只读索引进本地 SQLite（FTS5 全文索引），支持关键词搜索与原文预览；也可用 ", el("code", { text: "wbmux memory mcp" }), " 把历史会话当长期记忆接给 Agent（原侧边栏「数据导入」入口已由记忆库取代）"],
      ["会话中心：按体量给会话打标（大上下文 / 媒体多 / 超大文件）并自动勾选候选；「清理已选」先预演清单、执行前备份数据库、正文移入回收站，也可勾选「永久删除（不进回收站）」并二次确认"],
      ["会话交接：一键把当前对话提炼成交接文档（保存到 ~/.wbmux/handoffs/）并复制短提示词；小面板可查看、删除与清理旧交接，优先识别客户端里正打开的对话，切回几小时前的会话也能交接"],
      ["多账号故障转移：国际内置后端返回 429 / 402 时自动换健康账号重试（最多 3 次，失败账号冷却 15 分钟）；默认仅本次请求换号、不改主账号，设置页可勾选「故障转移时自动切换主账号」"],
      ["右上角小面板：「更多」折叠改为 额度 / 用量 / 操作 / 会话 四个标签页，一屏只看一类，不用再滚一条长列表"]
    ]));

    // 3. 边界与反馈
    body.appendChild(annSection("③ 使用边界与反馈", [
      ["目前只优化了", el("b", { text: "国内版" }), "的使用体验"],
      ["客户端右上角的 wbmux 看板（胶囊 / 面板）目前", el("b", { text: "只支持模型转发" }), "，", el("b", { text: "不支持在同一个客户端里随意切换国内 / 国际" }), "；需要两端同时用请分别启动两个客户端"],
      ["国际版的问题欢迎提出 Issue：", annLink("https://github.com/HMuSeaB/wbmux/issues", "https://github.com/HMuSeaB/wbmux/issues")]
    ]));

    var foot = el("div", { class: "modal-foot", style: "justify-content:space-between;align-items:center" });
    foot.appendChild(el("span", {
      class: "hint",
      style: "margin:0",
      text: "关闭后本版本不再自动弹出；适配版本等长期内容可随时在侧边栏「适配公告」查看"
    }));
    var okBtn = el("button", { class: "primary", text: "我知道了" });
    okBtn.addEventListener("click", function () { closeAnnounceModal(true); });
    foot.appendChild(okBtn);

    var card = el("div", { class: "modal-card", style: "max-width:640px" }, [head, body, foot]);
    overlay.appendChild(card);
    overlay.addEventListener("click", function (ev) {
      if (ev.target === overlay) closeAnnounceModal(true);
    });
    document.body.appendChild(overlay);
  }

  function maybeShowAnnouncement() {
    if (announceSeen()) return;
    renderAnnouncementModal();
  }

  // 侧边栏「更新公告」按钮：随时手动打开（不受"已读"限制）。
  var btnAnnounce = document.getElementById("btn-announce");
  if (btnAnnounce) {
    btnAnnounce.addEventListener("click", function () { renderAnnouncementModal(); });
  }

  // 侧边栏「适配公告」按钮：长期有效，随时手动打开。
  var btnCompat = document.getElementById("btn-compat");
  if (btnCompat) {
    btnCompat.addEventListener("click", function () { renderCompatModal(); });
  }

  // 等首屏状态与页面渲染完成后再弹，避免刚打开就挡住界面。
  setTimeout(maybeShowAnnouncement, 900);

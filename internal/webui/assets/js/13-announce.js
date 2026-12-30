  // ---------- 版本公告 ----------
  //
  // 新版本第一次打开界面时弹一次，把「适配哪个客户端版本、去哪下载、这次改了什么、
  // 哪些事目前还不支持」一次说清——不然很多用户根本不知道要停在 5.13.2，
  // 也不知道右上角面板只能转发模型、不能切后端。
  //
  // 关闭后写入 localStorage（按公告 ID 记），同一版本不再自动弹；侧边栏的
  // 「更新公告」按钮随时可以再次打开。公告内容更新时同步改 ANNOUNCE_ID。
  var ANNOUNCE_ID = "v1.27.0";
  var ANNOUNCE_SEEN_KEY = "wbmux.announcement.seen";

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

    // 1. 适配的客户端版本与下载地址
    body.appendChild(annSection("① 目前适配的 WorkBuddy 客户端版本", [
      ["推荐 / 已验证：", el("b", { text: "WorkBuddy 5.13.2" }), "（版本化安装布局，启动、进程管理与右上角面板均已适配）"],
      ["回退可用：", el("b", { text: "5.8.x" })],
      ["5.14+ 暂不适配：官方剥离了调试端口，右上角面板无法注入，建议停留在 5.13.2（wbmux 可代为阻止自动更新）"],
      ["WorkBuddy 官方历史版本下载页（推荐，国内直连快）：", annLink("https://www.codebuddy.cn/docs/workbuddy/Download-History", "https://www.codebuddy.cn/docs/workbuddy/Download-History")],
      ["5.13.2 Windows 64 位官方直链（腾讯云 COS，447.6 MB）：", annLink("https://acc-1258344699.cos.ap-guangzhou.myqcloud.com/workbuddy/saas/win32-x64-user/WorkBuddy-win32-x64-user-5.13.2.46730741-396a5079.exe", "https://acc-1258344699.cos.ap-guangzhou.myqcloud.com/workbuddy/saas/win32-x64-user/WorkBuddy-win32-x64-user-5.13.2.46730741-396a5079.exe")],
      ["WorkBuddy 官网最新版：", annLink("https://www.workbuddy.cn/", "https://www.workbuddy.cn/")],
      ["wbmux 最新版下载：", annLink("https://github.com/HMuSeaB/wbmux/releases", "https://github.com/HMuSeaB/wbmux/releases")],
      ["GitHub 较慢时的备用包（5.13.2 / 5.8.3 实测安装包，v1.26.0 Release 附件）：", annLink("https://github.com/HMuSeaB/wbmux/releases/tag/v1.26.0", "https://github.com/HMuSeaB/wbmux/releases/tag/v1.26.0")]
    ]));

    // 2. 本次更新重点
    body.appendChild(annSection("② 近期功能更新", [
      ["存储清理：按类别 / 会话 / 项目盘点客户端缓存，支持「打开文件夹」逐项核对；清理可选移入回收站，或勾选「永久删除（不进回收站）」并二次确认"],
      ["性能修复：3 秒巡检改用系统 API 与短期缓存，不再反复拉起 tasklist / netstat、全量扫描会话目录，常驻 CPU 明显下降，打开客户端时更跟手"],
      ["会话中心：可以查看并清理超期的历史会话；清理前先预演，默认移入回收站可还原"],
      ["数据导入：支持按计划将 Excel / CSV 增量导入 SQLite，适合定期台账"]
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
      text: "关闭后本版本不再自动弹出，可随时在侧边栏「更新公告」再次查看"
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

  // 等首屏状态与页面渲染完成后再弹，避免刚打开就挡住界面。
  setTimeout(maybeShowAnnouncement, 900);

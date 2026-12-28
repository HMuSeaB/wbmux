// 存储清理页的前端逻辑。
//
// 与 Sessions 页的分工：那边删"对话本身"（不可逆，走 /api/sessions/clean），
// 这里清"客户端缓存"（进回收站，走 /api/storage/*）。两套判据、两套护栏，
// 界面上也分开放，免得用户以为"清理缓存"会顺手删掉对话。
//
// 盘点一次要遍历几万个文件（实测 1–2 秒），所以只在切进这一页时算一次，
// 不进轮询；清理完成后用返回值更新数字，不重扫。

  var storageLast = null;

  function storageBytes(n) {
    if (!n) return "0 B";
    if (n >= 1073741824) return (n / 1073741824).toFixed(2) + " GB";
    if (n >= 1048576) return (n / 1048576).toFixed(1) + " MB";
    if (n >= 1024) return (n / 1024).toFixed(0) + " KB";
    return n + " B";
  }

  // storageOpenFolder 调系统资源管理器打开目录（只读核对，不删任何东西）。
  // 清理前先看一眼"这到底是什么"，比只给数字更让人放心。
  function storageOpenFolder(path) {
    if (!path) return;
    api("/api/open-folder", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path: path })
    }).catch(function (e) { toast("打开文件夹失败：" + e.message, "bad"); });
  }

  // storageFolderBtn 生成统一的「打开文件夹」按钮，title 里带完整路径方便悬停核对。
  function storageFolderBtn(path, label) {
    var btn = el("button", {
      class: "ghost compact",
      text: label || "打开文件夹",
      title: path || "没有可打开的目录"
    });
    if (!path) {
      btn.disabled = true;
    } else {
      btn.addEventListener("click", function () { storageOpenFolder(path); });
    }
    return btn;
  }

  // storagePermanent 读取"永久删除（不进回收站）"开关。
  // 默认关闭；只有用户主动勾选才在 prune 请求里带 permanent=true。
  function storagePermanent() {
    var chk = document.getElementById("chk-storage-permanent");
    return !!(chk && chk.checked);
  }

  // storagePruneConfirm 统一清理确认框：普通模式说明进回收站可还原；
  // 永久模式明确警告并要二次确认，避免一键把备份彻底删光。
  function storagePruneConfirm(title, detail, perm) {
    if (!perm) {
      return confirm(title + "\n\n" + detail + "\n全部移入回收站，可以还原。\n\n继续？");
    }
    return confirm(title + "\n\n" + detail +
      "\n\n⚠️ 已勾选「永久删除」：不进回收站，删了无法恢复！\n\n继续？") &&
      confirm("再次确认：以上内容将被永久删除且无法恢复。\n\n确定继续？");
  }

  // storageRange 返回当前选择：{all:boolean, days:number}。
  //
  // 为什么要有"全部"：默认 14 天判据下，一个刚清过不久的机器会显示
  // "占用 2.85GB、可回收 0 B"，用户以为清不掉（2026-12-03 用户的反馈）。
  // 判据是保守的方向，但界面上必须给一个"我现在就想全清"的出口。
  function storageRange() {
    var sel = document.getElementById("storage-range");
    var v = sel ? sel.value : "14";
    if (v === "all") return { all: true, days: 14 };
    return { all: false, days: parseInt(v, 10) || 14 };
  }

  function storageOptsQuery() {
    var chk = document.getElementById("chk-storage-artifacts");
    var r = storageRange();
    var q = r.all ? "?all=1&emptyDays=7&days=" + r.days : "?days=" + r.days + "&emptyDays=7";
    return q + (chk && chk.checked ? "&artifacts=1" : "");
  }

  // 分类配色固定，别按顺序取色——否则勾一下开关整条图的颜色就换了，认不出来。
  var storageColors = {
    backups: "#6ea8fe", logs: "#f0b35b", traces: "#9d8df1",
    clipboard: "#6fd3c1", changesDetail: "#e08bb0", fileHistory: "#8ecf6a",
    emptySessions: "#8a94a6"
  };

  function renderStorageBar(rep) {
    var box = document.getElementById("storage-bar");
    if (!box) return;
    clear(box);
    var cats = (rep.categories || []).filter(function (c) { return (c.bytes || 0) > 0; });
    var total = 0;
    cats.forEach(function (c) { total += c.bytes; });
    if (!total) return;

    var bar = el("div", { class: "sbar" });
    cats.forEach(function (c) {
      var seg = el("span");
      seg.style.width = ((c.bytes / total) * 100).toFixed(2) + "%";
      seg.style.background = storageColors[c.key] || "#8a94a6";
      seg.title = c.label + "：" + storageBytes(c.bytes);
      bar.appendChild(seg);
    });
    box.appendChild(bar);

    var legend = el("div", { class: "sbar-legend" });
    cats.forEach(function (c) {
      var item = el("span");
      var dot = el("i");
      dot.style.background = storageColors[c.key] || "#8a94a6";
      item.appendChild(dot);
      item.appendChild(document.createTextNode(c.label + " " + storageBytes(c.bytes)));
      legend.appendChild(item);
    });
    box.appendChild(legend);
  }

  function renderStorage(rep) {
    var box = document.getElementById("storage-body");
    clear(box);
    storageLast = rep;
    renderStorageBar(rep);

    var table = el("table", { class: "stable" });
    var head = el("tr");
    ["类别", "占用", "文件数", "可回收", "查看", "清理"].forEach(function (t) {
      head.appendChild(el("th", { text: t }));
    });
    table.appendChild(head);

    (rep.categories || []).forEach(function (c) {
      var tr = el("tr");
      tr.appendChild(el("td", { text: c.label }));
      tr.appendChild(el("td", { class: "num", text: storageBytes(c.bytes) }));
      tr.appendChild(el("td", { class: "num", text: String(c.files || 0) }));
      var canFree = c.reclaimableBytes > 0;
      tr.appendChild(el("td", {
        class: "num",
        text: canFree ? storageBytes(c.reclaimableBytes) : "—",
        style: canFree ? "" : "opacity:.45"
      }));
      var open = el("td", { class: "act" });
      open.appendChild(storageFolderBtn(c.dir, "打开文件夹"));
      tr.appendChild(open);
      var act = el("td", { class: "act" });
      // 没有可回收项时不放按钮：点了什么都不会发生，比给出一个假按钮更糟。
      if (canFree) {
        var btn = el("button", { text: "清理", class: "" });
        btn.addEventListener("click", function () { pruneStorage(c); });
        act.appendChild(btn);
      }
      tr.appendChild(act);
      table.appendChild(tr);
    });
    box.appendChild(table);

    var total = 0;
    (rep.categories || []).forEach(function (c) { total += c.reclaimableBytes || 0; });
    box.appendChild(el("p", {
      class: "hint",
      style: "margin-top:10px",
      text: "共 " + storageBytes(rep.totalBytes || 0) + "，按当前判据可回收 " + storageBytes(total) +
        "；会话目录 " + (rep.sessionsTotal || 0) + " 个，其中空壳 " + (rep.sessionsEmpty || 0) + " 个。" +
        (rep.root ? "数据目录：" + rep.root + "。清理前可先点「打开文件夹」核对内容。" : "")
    }));
    if (!total && rep.categories && rep.categories.length) {
      var anyBytes = 0;
      rep.categories.forEach(function (c) { anyBytes += c.bytes || 0; });
      if (anyBytes > 0) {
        box.appendChild(el("p", {
          class: "hint",
          style: "color:var(--warn)",
          text: rep.all
            ? "「全部」模式下仍无可回收项：这些文件可能正被客户端占用。"
            : "按 " + (rep.days || 14) + " 天判据没有够旧的文件。把「范围」改成「全部（不论年龄）」，或勾上「把构建产物副本也算可回收」。"
        }));
      }
    }
    box.appendChild(el("p", {
      class: "hint",
      text: rep.exclusionsEnabled
        ? "排除规则守护中：客户端每次会话启动都会重写清单，缺的规则会在 90 秒内自动补回。"
        : "排除规则未启用：客户端重启后会用它自己的默认清单，构建产物与对话正文仍会被备份。"
    }));
  }

  function loadStorage() {
    var note = document.getElementById("storage-note");
    if (note) note.textContent = "正在盘点…";
    api("/api/storage/audit" + storageOptsQuery())
      .then(function (rep) {
        if (note) note.textContent = "";
        renderStorage(rep);
      })
      .catch(function (e) {
        if (note) note.textContent = "盘点失败：" + e.message;
      });
    loadStorageSessions();
    loadStorageProjects();
    loadStorageOthers();
    loadSandbox();
  }

  // loadStorageProjects 拉项目级聚合。与会话排行同源（都要扫会话库取项目路径），
  // 只是归组方式不同，所以各自请求、互不阻塞。
  function loadStorageProjects() {
    var box = document.getElementById("storage-projects");
    if (!box) return;
    box.textContent = "正在按项目归组…";
    api("/api/storage/projects" + storageOptsQuery())
      .then(function (data) { renderStorageProjects(data.projects || []); })
      .catch(function (e) { box.textContent = "项目统计失败：" + e.message; });
  }

  function renderStorageProjects(list) {
    var box = document.getElementById("storage-projects");
    clear(box);
    if (!list.length) {
      box.appendChild(el("p", { class: "hint", text: "没有可归组的会话。" }));
      return;
    }
    var table = el("table", { class: "stable" });
    var head = el("tr");
    ["项目", "会话", "备份", "合计", "可回收", ""].forEach(function (x) { head.appendChild(el("th", { text: x })); });
    table.appendChild(head);

    list.forEach(function (p) {
      var tr = el("tr");
      var name = el("td");
      name.appendChild(el("div", {
        text: p.project || "（未知项目）",
        style: "max-width:420px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap"
      }));
      tr.appendChild(name);
      tr.appendChild(el("td", { class: "num", text: String(p.sessions || 0) }));
      tr.appendChild(el("td", { class: "num", text: storageBytes(p.backupBytes || 0) }));
      tr.appendChild(el("td", { class: "num", text: storageBytes(p.bytes || 0) }));
      tr.appendChild(el("td", { class: "num", text: storageBytes(p.reclaimableBytes || 0) }));
      var act = el("td", { class: "act" });
      if ((p.reclaimableBytes || 0) > 0) {
        var btn = el("button", { text: "清这个项目" });
        btn.addEventListener("click", function () { pruneProject(p); });
        act.appendChild(btn);
      } else {
        act.appendChild(el("span", { class: "sess-muted", text: "范围外" }));
      }
      tr.appendChild(act);
      table.appendChild(tr);
    });
    box.appendChild(table);
  }

  function pruneProject(p) {
    var name = p.project || "未知项目";
    var perm = storagePermanent();
    if (!storagePruneConfirm(
      "清理项目「" + name + "」下 " + (p.sessions || 0) + " 条会话的备份：",
      "将回收 " + storageBytes(p.reclaimableBytes) + "\n只动这些会话的 modify_backup，不碰对话正文。",
      perm)) return;
    api("/api/storage/prune", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        dryRun: false,
        confirm: true,
        permanent: perm,
        sessionIds: p.ids || [],
        days: storageRange().days,
        emptyDays: 7,
        all: storageRange().all,
        buildArtifacts: !!(document.getElementById("chk-storage-artifacts") || {}).checked
      })
    })
      .then(function (out) {
        var r = out.result || {};
        toast((perm ? "已永久删除 " : "已回收 ") + storageBytes(r.trashedBytes || 0), r.failed ? "bad" : "ok");
        loadStorage();
      })
      .catch(function (e) { toast("清理失败：" + e.message, "bad"); });
  }

  // loadStorageOthers 拉"不清理但占地方"的目录。它比分类总量慢（几十万小文件），
  // 所以单开一次请求，失败也不影响上面的表格。
  function loadStorageOthers() {
    var box = document.getElementById("storage-others");
    if (!box) return;
    box.textContent = "正在统计…";
    api("/api/storage/others")
      .then(function (data) { renderStorageOthers(data.others || []); })
      .catch(function (e) { box.textContent = "统计失败：" + e.message; });
  }

  function renderStorageOthers(list) {
    var box = document.getElementById("storage-others");
    clear(box);
    if (!list.length) {
      box.appendChild(el("p", { class: "hint", text: "没有其它占用目录。" }));
      return;
    }
    var table = el("table", { class: "stable" });
    var head = el("tr");
    ["项目", "占用", "文件数", "说明", "查看"].forEach(function (t) { head.appendChild(el("th", { text: t })); });
    table.appendChild(head);
    list.forEach(function (o) {
      var tr = el("tr");
      tr.appendChild(el("td", { text: o.label }));
      tr.appendChild(el("td", { class: "num", text: storageBytes(o.bytes) }));
      tr.appendChild(el("td", { class: "num", text: String(o.files || 0) }));
      tr.appendChild(el("td", { class: "sess-muted", text: o.note || "" }));
      var act = el("td", { class: "act" });
      act.appendChild(storageFolderBtn(o.dir, "打开目录"));
      tr.appendChild(act);
      table.appendChild(tr);
    });
    box.appendChild(table);
    var total = 0;
    list.forEach(function (o) { total += o.bytes || 0; });
    box.appendChild(el("p", {
      class: "hint",
      style: "margin-top:8px",
      text: "合计 " + storageBytes(total) + "，本页不处理。要减小它们：对话正文去「会话中心」删会话。"
    }));
  }

  // loadStorageSessions 拉会话级排行。与分类盘点分开请求：排行要顺带扫会话库
  // 取标题，比数文件慢，失败也不该把上面的表格带崩。
  function loadStorageSessions() {
    var box = document.getElementById("storage-sessions");
    if (!box) return;
    box.textContent = "正在统计会话…";
    api("/api/storage/sessions" + storageOptsQuery() + "&limit=15")
      .then(function (data) { renderStorageSessions(data.sessions || [], data.scanError); })
      .catch(function (e) { box.textContent = "会话统计失败：" + e.message; });
  }

  function storageWhen(ms) {
    if (!ms) return "—";
    var d = new Date(ms), now = new Date();
    var days = Math.floor((now - d) / 86400000);
    if (days <= 0) return "今天";
    if (days === 1) return "昨天";
    if (days < 30) return days + " 天前";
    return d.getFullYear() + "-" + String(d.getMonth() + 1).padStart(2, "0") + "-" + String(d.getDate()).padStart(2, "0");
  }

  function renderStorageSessions(list, scanErr) {
    var box = document.getElementById("storage-sessions");
    clear(box);
    if (!list.length) {
      box.appendChild(el("p", { class: "hint", text: "没有可统计的会话目录。" }));
      return;
    }
    var table = el("table", { class: "stable" });
    var head = el("tr");
    ["会话", "备份", "索引", "合计", "最后活跃", ""].forEach(function (t) {
      head.appendChild(el("th", { text: t }));
    });
    table.appendChild(head);

    list.forEach(function (s) {
      var tr = el("tr");
      var title = el("td");
      // 标题可能扫不出来（会话记录已删/库被锁）——退回 ID 前 8 位，
      // 不要让整行变成空白，那样用户更不知道该清谁。
      title.appendChild(el("div", { text: s.title || ("会话 " + (s.id || "").slice(0, 8)) }));
      if (s.project) {
        title.appendChild(el("div", {
          class: "desc",
          style: "font-size:11px;opacity:.6;max-width:320px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap",
          text: s.project
        }));
      }
      tr.appendChild(title);
      tr.appendChild(el("td", { class: "num", text: storageBytes(s.backupBytes || 0) }));
      tr.appendChild(el("td", { class: "num", text: storageBytes(s.metaBytes || 0) }));
      tr.appendChild(el("td", { class: "num", text: storageBytes(s.bytes || 0) }));
      tr.appendChild(el("td", { text: storageWhen(s.lastModMs) }));
      var act = el("td", { class: "act" });
      var actions = el("div", { style: "display:flex;gap:6px;justify-content:flex-end;align-items:center" });
      actions.appendChild(storageFolderBtn(s.dir, "打开目录"));
      if ((s.reclaimableBytes || 0) > 0) {
        var btn = el("button", { text: "清这条" });
        btn.addEventListener("click", function () { pruneSession(s); });
        actions.appendChild(btn);
      } else if ((s.backupBytes || 0) > 0) {
        // 有备份但按当前范围不算"可回收"——直接说破，否则用户以为没得清。
        actions.appendChild(el("span", { class: "sess-muted", text: "范围外" }));
      }
      act.appendChild(actions);
      tr.appendChild(act);
      table.appendChild(tr);
    });
    box.appendChild(table);

    var total = 0;
    list.forEach(function (s) { total += s.reclaimableBytes || 0; });
    box.appendChild(el("p", {
      class: "hint",
      style: "margin-top:8px",
      text: "前 " + list.length + " 个会话合计可回收 " + storageBytes(total) + "。" +
        (scanErr ? "（标题读取失败：" + scanErr + "）" : "")
    }));
  }

  // pruneSession 清单个会话的备份。
  function pruneSession(s) {
    var name = s.title || ("会话 " + (s.id || "").slice(0, 8));
    var perm = storagePermanent();
    if (!storagePruneConfirm(
      "清理「" + name + "」的备份：",
      "将回收 " + storageBytes(s.reclaimableBytes) + "\n只动这个会话的 modify_backup，不碰对话正文与其他会话。",
      perm)) return;
    api("/api/storage/prune", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        dryRun: false,
        confirm: true,
        permanent: perm,
        sessionId: s.id,
        days: storageRange().days,
        emptyDays: 7,
        all: storageRange().all,
        buildArtifacts: !!(document.getElementById("chk-storage-artifacts") || {}).checked
      })
    })
      .then(function (out) {
        var r = out.result || {};
        toast((perm ? "已永久删除 " : "已回收 ") + storageBytes(r.trashedBytes || 0), r.failed ? "bad" : "ok");
        loadStorage();
      })
      .catch(function (e) { toast("清理失败：" + e.message, "bad"); });
  }

  // pruneStorage 对单个类别执行清理。确认框里写清"多少、去哪"，
  // 因为用户真正要判断的是"这些文件是不是我还能找回来的"。
  function pruneStorage(cat) {
    var perm = storagePermanent();
    if (!storagePruneConfirm(
      "清理「" + cat.label + "」：",
      "将回收 " + storageBytes(cat.reclaimableBytes) + "（" + cat.reclaimableFiles + " 个文件）",
      perm)) return;
    api("/api/storage/prune", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        dryRun: false,
        confirm: true,
        permanent: perm,
        kinds: [cat.key],
        days: storageRange().days,
        emptyDays: 7,
        all: storageRange().all,
        buildArtifacts: !!(document.getElementById("chk-storage-artifacts") || {}).checked
      })
    })
      .then(function (out) {
        var r = out.result || {};
        var msg = (perm ? "已永久删除 " : "已回收 ") + storageBytes(r.trashedBytes || 0);
        if (r.failed) msg += "，" + r.failed + " 个失败（可能被占用）";
        toast(msg, r.failed ? "bad" : "ok");
        loadStorage();
      })
      .catch(function (e) { toast("清理失败：" + e.message, "bad"); });
  }

  function storageExclude(action, label) {
    var note = document.getElementById("storage-exclude-note");
    if (!confirm(label + "？\n\n这会改客户端会话目录里的 excluded_backup_roots.json，" +
      "只影响最近 30 天活跃的会话；原有规则不动。")) return;
    api("/api/storage/exclude", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action: action, confirm: true, activeDays: 30 })
    })
      .then(function (out) {
        var r = out.result || {};
        var msg = action === "add"
          ? "已给 " + (r.sessions || 0) + " 个会话补了 " + (r.added || 0) + " 条规则"
          : "已从 " + (r.sessions || 0) + " 个会话移除 " + (r.removed || 0) + " 条规则";
        if (r.errors && r.errors.length) msg += "，" + r.errors.length + " 个会话失败";
        if (note) note.textContent = msg;
        toast(msg, r.errors && r.errors.length ? "bad" : "ok");
      })
      .catch(function (e) { toast("改排除规则失败：" + e.message, "bad"); });
  }

  // ---- 命令审计日志（logs/sandbox）----
  //
  // 为什么单独一块、不并进上面的分类表：它的判据是"整天离今天多远"，执行是
  // 永久删除。混进同一个"清理"按钮列里，用户会默认它也进回收站——而这一类
  // 恰恰不能进（会在 C 盘再占一份）。语义不同就别共用一列按钮。
  function renderSandbox(rep) {
    var box = document.getElementById("sandbox-body");
    if (!box) return;
    clear(box);
    var days = rep.days || [];
    if (!days.length) {
      box.appendChild(el("p", { class: "hint", text: "没有天目录，无需处理。" }));
      return;
    }

    var table = el("table", { class: "tbl" });
    var head = el("thead");
    var hr = el("tr");
    ["日期", "大小", "文件数", "状态"].forEach(function (t) {
      hr.appendChild(el("th", { text: t }));
    });
    head.appendChild(hr);
    table.appendChild(head);

    var body = el("tbody");
    days.forEach(function (d) {
      var tr = el("tr");
      tr.appendChild(el("td", { text: d.day }));
      tr.appendChild(el("td", { class: "num", text: storageBytes(d.bytes) }));
      tr.appendChild(el("td", { class: "num", text: String(d.files || 0) }));
      var label = d.inUse
        ? (d.day === rep.today ? "在用（今天，不清理）" : "不清理（非日期目录）")
        : (d.reclaimable ? "可回收" : "保留期内");
      tr.appendChild(el("td", { text: label, style: d.reclaimable ? "" : "opacity:.55" }));
      body.appendChild(tr);
    });
    table.appendChild(body);
    box.appendChild(table);

    box.appendChild(el("p", {
      class: "hint",
      style: "margin-top:10px",
      text: "合计 " + storageBytes(rep.totalBytes || 0) + " / " + (rep.totalFiles || 0) + " 个文件，按 " +
        (rep.retainDays || 7) + " 天可回收 " + storageBytes(rep.reclaimableBytes || 0) +
        (rep.biggestBytes ? "；最大单文件 " + storageBytes(rep.biggestBytes) + "（这一类没有单文件上限）" : "") + "。"
    }));
  }

  function loadSandbox() {
    var note = document.getElementById("sandbox-note");
    if (note) note.textContent = "正在盘点…";
    api("/api/storage/sandbox")
      .then(function (rep) {
        if (note) note.textContent = "";
        renderSandbox(rep);
        var btn = document.getElementById("btn-sandbox-prune");
        if (btn) btn.disabled = !(rep.reclaimableBytes > 0);
      })
      .catch(function (e) {
        if (note) note.textContent = "盘点失败：" + e.message;
      });
  }

  // pruneSandbox 先要一次预演，把"要删哪几天"摆到确认框里。
  // 用户看不到清单就点确认，等于把永久删除变成一个盲操作。
  function pruneSandbox() {
    api("/api/storage/sandbox/prune", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ dryRun: true })
    })
      .then(function (pre) {
        var plan = pre.plan || {};
        var items = plan.items || [];
        if (!items.length) {
          toast("没有到期的天目录", "ok");
          return null;
        }
        var names = items.map(function (it) {
          return String(it.path || "").replace(/[\\/]+$/, "").split(/[\\/]/).pop();
        }).join("、");
        if (!confirm("清理命令审计日志：\n\n" + names + "\n共 " + storageBytes(plan.bytes || 0) +
          "\n\n这一类默认永久删除（不进回收站），删了无法恢复。\n今天那一天的目录不在计划里。\n\n继续？")) {
          return null;
        }
        return api("/api/storage/sandbox/prune", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ dryRun: false, confirm: true })
        }).then(function (out) {
          var r = out.result || {};
          var msg = "已删除 " + (r.trashed || 0) + " 个天目录 / " + storageBytes(r.trashedBytes || 0);
          if (r.failed) msg += "，" + r.failed + " 个失败（可能被占用）";
          toast(msg, r.failed ? "bad" : "ok");
          loadSandbox();
        });
      })
      .catch(function (e) { toast("清理失败：" + e.message, "bad"); });
  }

  document.getElementById("btn-storage-scan").addEventListener("click", loadStorage);
  var btnStorageRoot = document.getElementById("btn-storage-open-root");
  if (btnStorageRoot) {
    btnStorageRoot.addEventListener("click", function () {
      if (storageLast && storageLast.root) {
        storageOpenFolder(storageLast.root);
      } else {
        toast("还没盘点完成，稍后再试", "info");
      }
    });
  }
  document.getElementById("chk-storage-artifacts").addEventListener("change", loadStorage);
  document.getElementById("storage-range").addEventListener("change", loadStorage);
  document.getElementById("btn-storage-exclude-add").addEventListener("click", function () {
    storageExclude("add", "补齐构建产物排除规则");
  });
  document.getElementById("btn-storage-exclude-remove").addEventListener("click", function () {
    storageExclude("remove", "撤销我们加过的排除规则");
  });
  document.getElementById("btn-sandbox-prune").addEventListener("click", pruneSandbox);

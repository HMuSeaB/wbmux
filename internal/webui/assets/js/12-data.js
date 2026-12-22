// 数据导入页的前端逻辑：Excel/CSV → SQLite 定时增量，给 BI 看板供数。
//
// 对应后端 /api/data/*（internal/webui/datapage.go 与 internal/dataimport）。
// 同步是本地确定性逻辑，不经过模型；界面只负责表单、任务卡片与即时反馈。

  var dataDefaultDb = "";
  var dataSyncing = false;

  function dataVal(id) {
    var node = document.getElementById(id);
    return node ? String(node.value || "").trim() : "";
  }

  function loadDataPage() {
    api("/api/data/jobs").then(function (res) {
      dataDefaultDb = res.defaultDb || "";
      renderDataJobs(res.jobs || []);
    }).catch(function (e) {
      var box = document.getElementById("data-jobs");
      if (box) {
        clear(box);
        box.appendChild(el("p", { class: "hint", text: "读取数据导入任务失败：" + e.message }));
      }
    });
  }

  function renderDataJobs(jobs) {
    var box = document.getElementById("data-jobs");
    if (!box) return;
    clear(box);
    var note = document.getElementById("data-note");
    if (note) note.textContent = dataDefaultDb ? "默认 SQLite：" + dataDefaultDb : "";
    if (!jobs.length) {
      box.appendChild(el("p", {
        class: "hint",
        text: "还没有数据导入任务。填写上方数据源路径后点「新增任务」，首次同步会创建 SQLite 表；之后可交给定时同步或 BI 直接读取。"
      }));
      return;
    }
    jobs.forEach(function (j) { box.appendChild(renderDataJobCard(j)); });
  }

  function formatDataTime(s) {
    if (!s) return "";
    var d = new Date(s);
    if (isNaN(d.getTime())) return String(s);
    function p(n) { return n < 10 ? "0" + n : "" + n; }
    return d.getFullYear() + "-" + p(d.getMonth() + 1) + "-" + p(d.getDate()) +
      " " + p(d.getHours()) + ":" + p(d.getMinutes()) + ":" + p(d.getSeconds());
  }

  function renderDataJobCard(j) {
    var card = el("div", { class: "card data-job" });

    var head = el("div", { class: "card-head" });
    head.appendChild(el("div", { class: "data-job-title" }, [
      el("span", { class: "card-title", text: j.name || j.table }),
      el("span", { class: "card-sub", text: j.table + "  ·  " + (j.resolvedDb || "") })
    ]));
    var pills = el("div", { class: "row", style: "gap:6px" });
    if (j.lastStatus === "ok") pills.appendChild(pill("已同步", "ok"));
    else if (j.lastStatus === "error") pills.appendChild(pill("上次失败", "bad"));
    else pills.appendChild(pill("尚未同步", "ghost"));
    if (j.intervalMinutes > 0) {
      pills.appendChild(pill("每 " + j.intervalMinutes + " 分钟", j.enabled ? "info" : "ghost"));
    } else {
      pills.appendChild(pill("仅手动", "ghost"));
    }
    head.appendChild(pills);
    card.appendChild(head);

    var meta = el("div", { class: "data-job-meta" });
    meta.appendChild(el("span", { text: "数据源：" + j.source + (j.sheet ? "（" + j.sheet + "）" : "") }));
    meta.appendChild(el("span", {
      text: "去重主键：" + ((j.keyColumns && j.keyColumns.length) ? j.keyColumns.join("、") : "整行内容")
    }));
    if (j.lastRunAt) {
      meta.appendChild(el("span", {
        text: "上次同步 " + formatDataTime(j.lastRunAt) + "：读取 " + (j.lastSeen || 0) +
          " 行，新增 " + (j.lastInserted || 0) + "，跳过重复 " + (j.lastSkipped || 0)
      }));
    }
    if (j.lastStatus === "error" && j.lastError) {
      meta.appendChild(el("span", { class: "data-job-err", text: "错误：" + j.lastError }));
    }
    if (j.lastSchemaNote) {
      meta.appendChild(el("span", { class: "data-job-note", text: "结构变化：" + j.lastSchemaNote }));
    }
    card.appendChild(meta);

    var actions = el("div", { class: "row", style: "margin-top:10px" });
    var btnSync = el("button", { class: "primary compact", html: ICO("reload", "ico-sm") + "立即同步" });
    btnSync.addEventListener("click", function () { syncDataJob(j.id, btnSync); });
    actions.appendChild(btnSync);

    if (j.intervalMinutes > 0) {
      var label = el("label", { class: "check", style: "margin:0" });
      var chk = el("input", { type: "checkbox" });
      chk.checked = !!j.enabled;
      chk.addEventListener("change", function () { updateDataJobEnabled(j, chk); });
      label.appendChild(chk);
      label.appendChild(el("span", { text: "参与定时同步" }));
      actions.appendChild(label);
    }

    var btnDel = el("button", { class: "danger compact", html: ICO("trash", "ico-sm") + "删除" });
    btnDel.addEventListener("click", function () { removeDataJob(j); });
    actions.appendChild(btnDel);

    card.appendChild(actions);
    return card;
  }

  function dataToastResult(res) {
    var errs = res.errors || [];
    var results = res.results || [];
    if (errs.length) {
      toast(errs.join("；"), "bad");
      return;
    }
    if (results.length === 1) {
      var r = results[0];
      var msg = "同步完成：读取 " + r.seen + " 行，新增 " + r.inserted + "，跳过重复 " + r.skipped;
      if (r.created) msg += "（已新建表 " + r.table + "）";
      if (r.note) msg += "；结构变化：" + r.note;
      toast(msg, "ok");
      return;
    }
    var inserted = 0, skipped = 0, seen = 0;
    results.forEach(function (r) { seen += r.seen || 0; inserted += r.inserted || 0; skipped += r.skipped || 0; });
    toast("同步完成 " + results.length + " 个任务：读取 " + seen + " 行，新增 " + inserted + "，跳过重复 " + skipped, "ok");
  }

  function syncDataJob(id, btn) {
    if (dataSyncing) { toast("已有同步正在进行，请稍候", "bad"); return; }
    dataSyncing = true;
    if (btn) {
      btn.disabled = true;
      btn.innerHTML = ICO("reload", "ico-sm") + "同步中…";
    }
    api("/api/data/sync", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: id })
    }).then(function (res) {
      dataSyncing = false;
      dataToastResult(res);
      loadDataPage();
    }).catch(function (e) {
      dataSyncing = false;
      toast("同步失败：" + e.message, "bad");
      if (btn) {
        btn.disabled = false;
        btn.innerHTML = ICO("reload", "ico-sm") + "立即同步";
      }
      loadDataPage();
    });
  }

  function syncAllDataJobs(btn) {
    if (dataSyncing) { toast("已有同步正在进行，请稍候", "bad"); return; }
    dataSyncing = true;
    if (btn) {
      btn.disabled = true;
      btn.innerHTML = ICO("reload", "ico-sm") + "同步中…";
    }
    api("/api/data/sync", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ all: true })
    }).then(function (res) {
      dataSyncing = false;
      if (btn) {
        btn.disabled = false;
        btn.innerHTML = ICO("reload", "ico-sm") + "全部同步";
      }
      dataToastResult(res);
      loadDataPage();
    }).catch(function (e) {
      dataSyncing = false;
      if (btn) {
        btn.disabled = false;
        btn.innerHTML = ICO("reload", "ico-sm") + "全部同步";
      }
      toast("同步失败：" + e.message, "bad");
      loadDataPage();
    });
  }

  function addDataJob(btn) {
    var source = dataVal("ipt-data-source");
    if (!source) {
      toast("请先填写数据源文件路径", "bad");
      var srcEl = document.getElementById("ipt-data-source");
      if (srcEl) srcEl.focus();
      return;
    }
    var everyRaw = dataVal("ipt-data-every") || "0";
    var every = parseInt(everyRaw, 10);
    if (!/^\d+$/.test(everyRaw) || isNaN(every) || every < 0) {
      toast("自动间隔需要是非负整数（分钟，0 表示仅手动）", "bad");
      return;
    }
    var keys = dataVal("ipt-data-key").split(/[,，]/).map(function (s) { return s.trim(); }).filter(function (s) { return !!s; });
    var payload = {
      source: source,
      table: dataVal("ipt-data-table"),
      sheet: dataVal("ipt-data-sheet"),
      keyColumns: keys,
      intervalMinutes: every,
      dbPath: dataVal("ipt-data-db"),
      enabled: true
    };
    if (btn) btn.disabled = true;
    api("/api/data/jobs", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    }).then(function (res) {
      if (btn) btn.disabled = false;
      var j = res.job || {};
      toast("已新增任务「" + (j.name || j.table || "") + "」→ " + (j.resolvedDb || ""), "ok");
      ["ipt-data-source", "ipt-data-table", "ipt-data-sheet", "ipt-data-key", "ipt-data-db"].forEach(function (id) {
        var n = document.getElementById(id);
        if (n) n.value = "";
      });
      var ev = document.getElementById("ipt-data-every");
      if (ev) ev.value = "0";
      loadDataPage();
    }).catch(function (e) {
      if (btn) btn.disabled = false;
      toast("新增任务失败：" + e.message, "bad");
    });
  }

  function updateDataJobEnabled(job, chk) {
    api("/api/data/jobs/update", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: job.id, enabled: !!chk.checked })
    }).then(function () {
      toast(chk.checked ? "已启用定时同步" : "已暂停定时同步", "ok");
      loadDataPage();
    }).catch(function (e) {
      chk.checked = !chk.checked;
      toast("保存失败：" + e.message, "bad");
    });
  }

  function removeDataJob(job) {
    if (!window.confirm("删除任务「" + (job.name || job.id) + "」？\n只删除同步任务，已导入的 SQLite 数据和表不会删除。")) return;
    api("/api/data/jobs/remove", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: job.id })
    }).then(function () {
      toast("已删除任务", "ok");
      loadDataPage();
    }).catch(function (e) {
      toast("删除失败：" + e.message, "bad");
    });
  }

  var dataAddBtn = document.getElementById("btn-data-add");
  if (dataAddBtn) dataAddBtn.addEventListener("click", function () { addDataJob(this); });
  var dataSyncAllBtn = document.getElementById("btn-data-sync-all");
  if (dataSyncAllBtn) dataSyncAllBtn.addEventListener("click", function () { syncAllDataJobs(this); });
  var dataRefreshBtn = document.getElementById("btn-data-refresh");
  if (dataRefreshBtn) dataRefreshBtn.addEventListener("click", loadDataPage);

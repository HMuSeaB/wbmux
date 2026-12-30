// 记忆库页的前端逻辑：本地会话原始日志 → SQLite+FTS5 记忆库的索引状态、检索与原文查看。
//
// 对应后端 /api/memory/*（internal/webui/memorypage.go 与 internal/memory）。
// 索引是后台长任务：POST /api/memory/index 立即返回，这里每秒轮询 stats，
// 直到 indexing 变回 false。全量首次（几百 MB jsonl）约半分钟到一分钟。

  var memPollTimer = null;
  var memSearching = false;

  function memEl(id) {
    return document.getElementById(id);
  }

  function memInt(n) {
    return Number(n || 0).toLocaleString();
  }

  function fmtMemBytes(n) {
    n = Number(n || 0);
    if (n < 1024) return n + " B";
    var units = ["KB", "MB", "GB", "TB"], v = n, i = -1;
    do { v /= 1024; i++; } while (v >= 1024 && i < units.length - 1);
    return v.toFixed(1) + " " + units[i];
  }

  function formatMemTime(ms) {
    if (!ms) return "";
    var d = new Date(Number(ms));
    if (isNaN(d.getTime())) return "";
    function p(n) { return n < 10 ? "0" + n : "" + n; }
    return d.getFullYear() + "-" + p(d.getMonth() + 1) + "-" + p(d.getDate()) + " " + p(d.getHours()) + ":" + p(d.getMinutes());
  }

  function memSourceLabel(s) {
    if (s === "wb-cn") return "WorkBuddy 国内";
    if (s === "wb-intl") return "WorkBuddy 国际";
    if (s === "claude") return "Claude Code";
    return s || "未知来源";
  }

  function setMemoryStatus(text, kind) {
    var n = memEl("memory-status");
    if (!n) return;
    n.textContent = text || "";
    n.style.color = kind === "bad" ? "var(--bad)" : (kind === "ok" ? "var(--ok)" : "");
  }

  function clearMemoryPoll() {
    if (memPollTimer) {
      clearTimeout(memPollTimer);
      memPollTimer = null;
    }
  }

  function scheduleMemoryPoll() {
    if (memPollTimer) return;
    memPollTimer = setTimeout(function () {
      memPollTimer = null;
      loadMemoryPage();
    }, 1000);
  }

  function loadMemoryPage() {
    api("/api/memory/stats").then(function (st) {
      renderMemoryStats(st);
      if (st.indexing) scheduleMemoryPoll(); else clearMemoryPoll();
    }).catch(function (e) {
      setMemoryStatus("读取记忆库状态失败：" + e.message, "bad");
    });
  }

  function renderMemoryStats(st) {
    var note = memEl("memory-note");
    if (note) note.textContent = st.dbPath ? ("库：" + st.dbPath) : "";

    var ev = memEl("mem-kpi-events"), se = memEl("mem-kpi-sessions");
    var sz = memEl("mem-kpi-size"), fi = memEl("mem-kpi-files");
    if (ev) ev.textContent = st.exists ? memInt(st.events) : "—";
    if (se) se.textContent = st.exists ? memInt(st.sessions) : "—";
    if (sz) sz.textContent = st.exists ? fmtMemBytes(st.dbSizeBytes) : "—";
    if (fi) fi.textContent = st.exists ? memInt(st.files) : "—";

    if (st.indexing) {
      setMemoryStatus("索引中…（首次全量约半分钟到一分钟）", "info");
    } else if (st.lastIndexError) {
      setMemoryStatus("上次索引失败：" + st.lastIndexError, "bad");
    } else if (st.lastIndex) {
      setMemoryStatus("上次索引：扫描 " + st.lastIndex.scannedFiles + " 个文件，新增 " +
        st.lastIndex.newEvents + " 条事件（" + (st.lastIndex.durationMs / 1000).toFixed(1) + "s）", "ok");
    } else {
      setMemoryStatus("", "");
    }

    var sum = memEl("memory-summary");
    if (!sum) return;
    clear(sum);
    if (!st.exists) {
      sum.appendChild(el("div", {
        text: "记忆库还没建立：点「立即索引」扫描本机会话（首次约半分钟到一分钟）。目前会扫描 WorkBuddy（国内/国际）与 Claude Code 的本地会话 jsonl。"
      }));
      return;
    }
    var bits = (st.sources || []).map(function (s) {
      return memSourceLabel(s.source) + " " + memInt(s.sessions) + " 会话 / " + memInt(s.events) + " 事件";
    });
    if (st.firstTs) {
      bits.push("时间跨度 " + formatMemTime(st.firstTs) + " → " + formatMemTime(st.lastTs));
    }
    sum.appendChild(el("div", { text: bits.join("  ·  ") }));
    if (st.recent && st.recent.length) {
      var box = el("div", { class: "mem-recent" });
      st.recent.forEach(function (r) {
        box.appendChild(el("div", {
          text: formatMemTime(r.lastTs) + "  [" + memSourceLabel(r.source) + "]  " +
            (r.title || "（无标题）") + "  ·  " + memInt(r.events) + " 条" +
            (r.project ? "  ·  " + r.project : "")
        }));
      });
      sum.appendChild(box);
    }
  }

  function startMemoryIndex(full, btn) {
    if (full && !window.confirm("重建索引会清空现有记忆库（~/.wbmux/memory/memory.db）并从头扫描全部会话，耗时约半分钟到一分钟。继续？")) return;
    if (btn) btn.disabled = true;
    api("/api/memory/index", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ full: !!full })
    }).then(function () {
      if (btn) btn.disabled = false;
      setMemoryStatus(full ? "重建索引中…" : "索引中…", "info");
      loadMemoryPage();
    }).catch(function (e) {
      if (btn) btn.disabled = false;
      setMemoryStatus("启动索引失败：" + e.message, "bad");
    });
  }

  function searchMemory() {
    var input = memEl("ipt-memory-q");
    var box = memEl("memory-hits");
    var note = memEl("memory-search-note");
    var q = input ? String(input.value || "").trim() : "";
    if (!q) { if (input) input.focus(); return; }
    if (memSearching) return;
    memSearching = true;
    if (note) note.textContent = "搜索中…";
    api("/api/memory/search?q=" + encodeURIComponent(q) + "&limit=20").then(function (res) {
      memSearching = false;
      renderMemoryHits(res);
    }).catch(function (e) {
      memSearching = false;
      if (note) note.textContent = "";
      if (box) {
        clear(box);
        box.appendChild(el("p", { class: "hint", text: "搜索失败：" + e.message }));
      }
    });
  }

  function renderMemoryHits(res) {
    var box = memEl("memory-hits");
    var note = memEl("memory-search-note");
    if (!box) return;
    clear(box);
    var hits = res.hits || [];
    var total = res.total || 0;
    if (note) {
      note.textContent = total === 0 ? "" :
        "命中 " + memInt(total) + " 条" + (hits.length < total ? "，显示前 " + hits.length + " 条" : "") +
        (res.mode === "like" ? "（短词 LIKE 匹配）" : "（FTS trigram）");
    }
    if (!hits.length) {
      box.appendChild(el("p", { class: "hint", text: "没有命中。可以换个短一点的词，或确认记忆库已经建立。" }));
      return;
    }
    hits.forEach(function (h) {
      var card = el("div", { class: "card mem-hit" });
      var head = el("div", { class: "card-head", style: "margin-bottom:0" });
      head.appendChild(el("div", { class: "data-job-title" }, [
        el("span", { class: "card-title", text: "#" + h.id + "  " + (h.role ? h.role + "/" : "") + h.kind }),
        el("span", {
          class: "card-sub",
          text: formatMemTime(h.ts) + "  ·  " + memSourceLabel(h.source) + (h.project ? "  ·  " + h.project : "")
        })
      ]));
      var btn = el("button", { class: "ghost compact", text: "查看原文" });
      btn.addEventListener("click", function () { toggleMemoryRead(card, btn, h.id); });
      head.appendChild(btn);
      card.appendChild(head);
      card.appendChild(el("div", { class: "mem-hit-snippet", text: h.snippet || "" }));
      card.appendChild(el("div", { class: "mem-hit-meta", text: "会话 " + h.sessionId + " · 第 " + h.line + " 行" }));
      box.appendChild(card);
    });
  }

  function toggleMemoryRead(card, btn, id) {
    var existing = card.querySelector(".mem-read");
    if (existing) {
      existing.remove();
      btn.textContent = "查看原文";
      return;
    }
    btn.disabled = true;
    btn.textContent = "读取中…";
    api("/api/memory/read?id=" + encodeURIComponent(id)).then(function (res) {
      btn.disabled = false;
      btn.textContent = "收起原文";
      var ev = (res.events || [])[0];
      card.appendChild(el("div", { class: "mem-read", text: ev ? (ev.text || "") : "（没有找到这条事件）" }));
    }).catch(function (e) {
      btn.disabled = false;
      btn.textContent = "查看原文";
      toast("读取原文失败：" + e.message, "bad");
    });
  }

  (function bindMemoryPage() {
    var b1 = memEl("btn-memory-index");
    if (b1) b1.addEventListener("click", function () { startMemoryIndex(false, b1); });
    var b2 = memEl("btn-memory-reindex");
    if (b2) b2.addEventListener("click", function () { startMemoryIndex(true, b2); });
    var b3 = memEl("btn-memory-refresh");
    if (b3) b3.addEventListener("click", loadMemoryPage);
    var b4 = memEl("btn-memory-search");
    if (b4) b4.addEventListener("click", searchMemory);
    var q = memEl("ipt-memory-q");
    if (q) q.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter") {
        ev.preventDefault();
        searchMemory();
      }
    });
  })();

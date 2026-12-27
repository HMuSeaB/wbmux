  // ---------- 成长任务与福利中心 (Growth Hub) ----------
  var growthLastTasks = null;
  var growthBusyFlag = false;
  var growthCurrentFilter = "all";
  var growthHideClaimed = false;
  var growthAccountsData = null;
  var growthAccountsBusy = false;
  var growthAcctSelectedId = "";
  var growthAcctSelectedLabel = "";

  function inferJsTaskPeriod(code) {
    if (!code) return { period: "once", label: "一次性福利" };
    if (code.indexOf("Sequential_Tasks_") === 0 || code === "school_season") {
      return { period: "milestone", label: "连续阶段" };
    }
    if (code === "chat_5" || code === "Model_chat_GLM5.2" || code === "RichMeow_Chat" ||
        code === "Buddy_App" || code === "Buddy_App_QQ" || code === "automation_1" ||
        code === "expert_5" || code === "Expert_team_use_3") {
      return { period: "daily", label: "每日刷新" };
    }
    return { period: "once", label: "一次性福利" };
  }

  function growthBusy(on) {
    growthBusyFlag = on;
    ["btn-growth-sweep", "btn-growth-refresh", "btn-growth-comp-claim"].forEach(function (id) {
      var b = document.getElementById(id);
      if (b) b.disabled = on;
    });
    syncGrowthAcctButtons();
  }

  function growthAcctParam() {
    return growthAcctSelectedId ? ("?id=" + encodeURIComponent(growthAcctSelectedId)) : "";
  }

  function growthAcctReqId() {
    return growthAcctSelectedId || "";
  }

  function selectedGrowthAccountFromList(list) {
    if (!growthAcctSelectedId) return null;
    for (var i = 0; i < list.length; i++) {
      if (list[i].id === growthAcctSelectedId) return list[i];
    }
    return null;
  }

  function syncGrowthAcctButtons() {
    var locked = growthAccountsBusy || growthBusyFlag;
    var boxes = document.querySelectorAll(".growth-acct-cb");
    var checked = document.querySelectorAll(".growth-acct-cb:checked").length;
    var btnSelClaim = document.getElementById("btn-growth-acct-claim-selected");
    var btnSelSweep = document.getElementById("btn-growth-acct-sweep-selected");
    if (btnSelClaim) btnSelClaim.disabled = locked || checked === 0;
    if (btnSelSweep) btnSelSweep.disabled = locked || checked === 0;
    ["btn-growth-acct-refresh", "btn-growth-acct-add-cn", "btn-growth-acct-claim-all", "btn-growth-acct-sweep-all"].forEach(function (id) {
      var b = document.getElementById(id);
      if (b) b.disabled = locked;
    });
    boxes.forEach(function (cb) { cb.disabled = locked; });
    document.querySelectorAll(".growth-acct-view-btn").forEach(function (b) { b.disabled = locked; });
    var chkAll = document.getElementById("chk-growth-acct-select-all");
    if (chkAll) chkAll.checked = boxes.length > 0 && checked === boxes.length;
  }

  function updateGrowthViewLabel() {
    var lbl = document.getElementById("growth-view-account-label");
    if (!lbl) return;
    lbl.textContent = "当前查看：" + (growthAcctSelectedLabel || "主账号（当前活跃账号）");
  }

  function renderGrowthAccounts(data) {
    var box = document.getElementById("growth-acct-list");
    if (!box) return;
    clear(box);
    var list = (data && data.accounts) || [];
    var noteEl = document.getElementById("growth-acct-note");
    if (noteEl && data && data.note) noteEl.textContent = data.note;
    if (!list.length) {
      box.appendChild(el("div", { class: "hint",
        text: "账号池里还没有国内版账号。点上方「＋ 添加国内账号」加入（不抢占当前主账号），加入后这里会列出每个账号的成长收益概览。" }));
      syncGrowthAcctButtons();
      return;
    }
    var still = selectedGrowthAccountFromList(list);
    if (growthAcctSelectedId && !still) {
      growthAcctSelectedId = "";
      growthAcctSelectedLabel = "";
      updateGrowthViewLabel();
    }
    list.forEach(function (a) {
      var name = a.nickname || a.uid || a.id;
      var isViewing = !!growthAcctSelectedId && a.id === growthAcctSelectedId;
      var card = el("div", { class: "card",
        style: "padding:10px 14px;display:flex;align-items:center;gap:10px;flex-wrap:wrap" + (isViewing ? ";border-color:rgba(235,178,58,0.55)" : "") });
      var cb = el("input", { type: "checkbox", class: "growth-acct-cb", style: "margin:0" });
      cb.setAttribute("data-id", a.id);
      cb.addEventListener("change", syncGrowthAcctButtons);
      card.appendChild(cb);
      card.appendChild(el("span", { style: "font-weight:600;font-size:13px;color:var(--ink)", text: name }));
      card.appendChild(el("span", { class: "pill ghost", style: "font-size:10.5px", text: "国内版" }));
      if (a.isMain) card.appendChild(el("span", { class: "pill ok", style: "font-size:10.5px", text: "当前主账号" }));
      if (a.hasRefreshToken) card.appendChild(el("span", { class: "pill ghost", style: "font-size:10.5px", text: "⚡ 自动保鲜" }));
      if (isViewing) card.appendChild(el("span", { class: "pill warn", style: "font-size:10.5px", text: "正在查看" }));
      if (!a.ok) {
        card.appendChild(el("span", { class: "pill bad", style: "font-size:10.5px", text: "读取失败" }));
      } else {
        card.appendChild(el("span", { class: "pill " + (a.claimableCount > 0 ? "warn" : "ghost"), style: "font-size:10.5px",
          text: a.claimableCount > 0 ? ("待领 " + a.claimableCount + " 项") : ("待办 " + a.pendingCount + " 项") }));
        var rewardBits = [];
        if (a.pendingCredit > 0) rewardBits.push("+" + a.pendingCredit + " 积分");
        if (a.pendingEnergy > 0) rewardBits.push("+" + a.pendingEnergy + " 能量");
        if (rewardBits.length) card.appendChild(el("span", { class: "growth-reward-badge", text: rewardBits.join(" · ") }));
        if (a.claimableCount > 0) {
          card.appendChild(el("span", { class: "hint", style: "margin:0;font-size:11px",
            text: "可领 +" + (a.claimableCredit || 0) + "c / +" + (a.claimableEnergy || 0) + "e" }));
        }
        if (a.compensation && a.compensation.active && !a.compensation.claimed && a.compensation.credit_num > 0) {
          card.appendChild(el("span", { class: "pill warn", style: "font-size:10.5px", text: "🎁 补偿待领 +" + a.compensation.credit_num }));
        }
      }
      var viewBtn = el("button", { class: "ghost growth-acct-view-btn", style: "margin-left:auto;font-size:11.5px;padding:3px 10px",
        text: isViewing ? "已查看" : "查看任务" });
      viewBtn.addEventListener("click", function () { selectGrowthAccount(a); });
      card.appendChild(viewBtn);
      if (!a.ok && a.err) {
        card.appendChild(el("div", { class: "note bad", style: "flex-basis:100%;margin-top:2px", text: "读取失败：" + a.err }));
      }
      box.appendChild(card);
    });
    if (growthLastTasks) updateGrowthSidebarBadge(growthLastTasks);
    syncGrowthAcctButtons();
  }

  function selectGrowthAccount(account) {
    if (growthAccountsBusy || growthBusyFlag) return;
    growthAcctSelectedId = account ? account.id : "";
    growthAcctSelectedLabel = account ? (account.nickname || account.uid || account.id) : "";
    updateGrowthViewLabel();
    if (growthAccountsData) renderGrowthAccounts(growthAccountsData);
    loadDomesticGrowth(false);
    loadDomesticGrowthAccounts(true);
  }

  function loadDomesticGrowthAccounts(quiet) {
    var box = document.getElementById("growth-acct-list");
    if (!quiet && box && !growthAccountsData) {
      clear(box);
      box.appendChild(el("div", { class: "hint" }, [el("span", { class: "spinner" }), " 正在读取国内账号成长概览…"]));
    }
    if (!quiet) {
      growthAccountsBusy = true;
      syncGrowthAcctButtons();
    }
    api("/api/growth/domestic/accounts")
      .then(function (data) {
        growthAccountsData = data || { accounts: [] };
        renderGrowthAccounts(growthAccountsData);
      })
      .catch(function (e) {
        if (!quiet) toast("读取国内账号成长概览失败：" + e.message, "bad");
        if (box) {
          clear(box);
          box.appendChild(el("div", { class: "note bad", text: "读取国内账号成长概览失败：" + e.message }));
        }
      })
      .then(function () {
        if (!quiet) {
          growthAccountsBusy = false;
          syncGrowthAcctButtons();
        }
      });
  }

  function collectGrowthAcctRefs() {
    var refs = [];
    document.querySelectorAll(".growth-acct-cb:checked").forEach(function (cb) {
      refs.push({ side: "cn", id: cb.getAttribute("data-id") });
    });
    return refs;
  }

  function batchDomesticAccounts(mode, refs, all) {
    if (growthAccountsBusy || growthBusyFlag) return;
    var actionName = mode === "sweep" ? "扫荡" : "领奖";
    var payload = all ? { all: true } : { accounts: refs || [] };
    if (!all && (!refs || !refs.length)) {
      toast("请先勾选要" + actionName + "的国内账号", "bad");
      return;
    }
    growthAccountsBusy = true;
    growthBusy(true);
    var consoleBox = document.getElementById("growth-sweep-console");
    var logBox = document.getElementById("growth-sweep-log");
    var statusLabel = document.getElementById("growth-sweep-status");
    var progressLabel = document.getElementById("growth-sweep-progress");
    if (consoleBox) consoleBox.hidden = false;
    if (logBox) clear(logBox);
    if (statusLabel) statusLabel.textContent = "正在为" + (all ? "全部" : "选中的") + "国内账号批量" + actionName + "…";
    if (progressLabel) progressLabel.textContent = "运行中";
    var endpoint = mode === "sweep" ? "/api/growth/domestic/accounts/sweep" : "/api/growth/domestic/accounts/claim-all";
    api(endpoint, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload)
    }).then(function (res) {
      var results = (res && res.results) || [];
      if (statusLabel) statusLabel.textContent = res.note || ("批量" + actionName + "完成");
      if (progressLabel) progressLabel.textContent = "100%";
      if (logBox) {
        results.forEach(function (r) {
          var name = r.nickname || r.uid || r.id;
          var ok = !!r.ok;
          var sign = ok ? "✓ " : "⚠ ";
          var color = ok ? "var(--ok)" : "var(--bad)";
          var detail;
          if (ok) {
            detail = "完成 " + (r.tasksCompleted || 0) + " 项";
            if (r.tasksSkipped) detail += "（原已领 " + r.tasksSkipped + " 项）";
            if (r.creditGranted > 0) detail += "，入账 +" + r.creditGranted + " 积分";
            if (r.energyGranted > 0) detail += "，+" + r.energyGranted + " 能量";
            if (r.note) detail += " · " + r.note;
          } else {
            detail = "失败：" + (r.err || "未知错误");
          }
          logBox.appendChild(el("div", { style: "color:" + color + ";margin:2px 0",
            text: sign + "[" + name + "] " + detail }));
        });
        if (results.length) {
          logBox.appendChild(el("div", {
            style: "color:#ebb23a;font-weight:600;margin-top:6px;border-top:1px dashed var(--g4);padding-top:4px",
            text: "[" + new Date().toLocaleTimeString() + "] " + (res.note || "")
          }));
        }
        logBox.scrollTop = logBox.scrollHeight;
      }
      toast(res.note || ("批量" + actionName + "完成"), (res.failed || 0) > 0 ? "warn" : "ok");
      if ((res.credit || 0) > 0 || (res.energy || 0) > 0) {
        if (usageData) loadUsage(true, true);
      }
      loadDomesticGrowthAccounts(true);
      loadDomesticGrowth(true);
      loadDomesticGrowthAccounts(true);
    }).catch(function (e) {
      if (statusLabel) statusLabel.textContent = "批量" + actionName + "失败：" + e.message;
      if (progressLabel) progressLabel.textContent = "异常";
      if (logBox) {
        logBox.appendChild(el("div", { style: "color:var(--bad);margin-top:4px", text: "× 批量" + actionName + "异常：" + e.message }));
      }
      toast("批量" + actionName + "失败：" + e.message, "bad");
    }).then(function () {
      growthAccountsBusy = false;
      growthBusy(false);
      syncGrowthAcctButtons();
    });
  }

  function updateGrowthSidebarBadge(data) {
    var b = document.getElementById("nav-growth-badge");
    if (!b) return;
    // 有账号概览时优先展示所有国内账号的合计待领收益。
    if (growthAccountsData && growthAccountsData.accounts && growthAccountsData.accounts.length) {
      var anyOk = false, totalPending = 0, totalClaimable = 0;
      growthAccountsData.accounts.forEach(function (a) {
        if (!a.ok) return;
        anyOk = true;
        totalPending += (a.pendingCredit || 0);
        totalClaimable += (a.claimableCount || 0);
      });
      if (anyOk) {
        if (totalClaimable > 0) {
          b.textContent = "+" + totalPending + "c";
          b.style.background = "rgba(235,178,58,0.2)";
          b.style.color = "#ebb23a";
        } else {
          b.textContent = "已达成";
          b.style.background = "rgba(46,196,182,0.18)";
          b.style.color = "var(--ok)";
        }
        return;
      }
    }
    var items = (data && (data.items || data.tasks)) || [];
    if (!data || items.length === 0) {
      b.textContent = "+1950c";
      b.style.background = "rgba(235,178,58,0.2)";
      b.style.color = "#ebb23a";
      return;
    }
    var pendingCredit = (data.totalCreditPending !== undefined) ? data.totalCreditPending : (data.potential_credit || 0);
    var allClaimed = true;
    items.forEach(function (t) {
      var code = t.code || t.task_code || "";
      var canAuto = (t.can_automate !== undefined) ? t.can_automate : ((t.canAutomate !== undefined) ? t.canAutomate : (code !== "donate_author"));
      var isClaimed = !!t.claimed || t.accept_status === "claimed";
      if (canAuto && !isClaimed) allClaimed = false;
    });
    if (allClaimed) {
      b.textContent = "已达成";
      b.style.background = "rgba(46,196,182,0.18)";
      b.style.color = "var(--ok)";
    } else if (pendingCredit > 0) {
      b.textContent = "+" + pendingCredit + "c";
      b.style.background = "rgba(235,178,58,0.2)";
      b.style.color = "#ebb23a";
    } else {
      b.textContent = "待领奖";
      b.style.background = "rgba(255,107,107,0.2)";
      b.style.color = "#ff6b6b";
    }
  }

  function loadDomesticGrowth(quiet) {
    var list = document.getElementById("growth-tasks-list");
    if (!quiet && list && (!growthLastTasks || (!growthLastTasks.items && !growthLastTasks.tasks))) {
      clear(list);
      list.appendChild(el("div", { class: "hint", style: "grid-column:1/-1" }, [
        el("span", { class: "spinner" }),
        " 正在拉取国内侧最新任务列表与补偿状态…"
      ]));
    }
    if (!quiet) growthBusy(true);

    var acctQ = growthAcctParam();
    Promise.all([
      api("/api/growth/domestic/tasks" + acctQ),
      api("/api/growth/domestic/compensation" + acctQ).catch(function () { return { hasPending: false }; }),
      api("/api/growth/domestic/buddy" + acctQ).catch(function () { return null; }),
      api("/api/growth/domestic/guardian").catch(function () { return null; })
    ]).then(function (results) {
      var taskData = results[0];
      var compData = results[1];
      var buddyData = results[2];
      var guardianData = results[3];
      growthLastTasks = taskData;

      // 更新官方补偿横幅
      var banner = document.getElementById("growth-comp-banner");
      if (banner) {
        var hasComp = (compData && compData.hasPending) ||
          (taskData && taskData.compensation && taskData.compensation.active && !taskData.compensation.claimed && taskData.compensation.credit_num > 0);
        if (hasComp) {
          banner.hidden = false;
          var titleEl = document.getElementById("growth-comp-title");
          var descEl = document.getElementById("growth-comp-desc");
          var rewards = (compData && compData.rewards) || ("+" + (taskData.compensation ? taskData.compensation.credit_num : 500) + " 积分");
          if (titleEl) titleEl.textContent = "🎁 官方服务异常故障补偿待领取 (" + rewards + ")";
          if (descEl && compData && compData.desc) descEl.textContent = compData.desc;
          else if (descEl && taskData.compensation) descEl.textContent = "官方服务异常限时补偿礼包（有效截止至：" + taskData.compensation.end_time + "）";
        } else {
          banner.hidden = true;
        }
      }

      // 更新主战果卡片与侧边栏
      var statCredit = document.getElementById("growth-stat-credit");
      var statEnergy = document.getElementById("growth-stat-energy");
      var lastSync = document.getElementById("growth-last-sync");
      var pendingCredit = (taskData.totalCreditPending !== undefined) ? taskData.totalCreditPending : (taskData.potential_credit || 0);
      var pendingEnergy = (taskData.totalEnergyPending !== undefined) ? taskData.totalEnergyPending : (taskData.potential_energy || 0);
      if (statCredit) statCredit.textContent = "+" + pendingCredit;
      if (statEnergy) statEnergy.textContent = "+" + pendingEnergy;
      if (lastSync) {
        var d = new Date();
        lastSync.textContent = "同步于 " + d.toLocaleTimeString();
      }
      updateGrowthSidebarBadge(taskData);
      if (buddyData) renderBuddyPanel(buddyData, taskData, guardianData);

      // 渲染任务矩阵
      renderDomesticTasks(taskData);
    }).catch(function (e) {
      if (!quiet) toast("拉取成长任务失败：" + e.message, "bad");
      if (list) {
        clear(list);
        list.appendChild(el("div", { class: "note bad", style: "grid-column:1/-1", text: "拉取成长任务失败：" + e.message }));
      }
    }).then(function () {
      if (!quiet) growthBusy(false);
    });
  }

  function renderDomesticTasks(data) {
    var list = document.getElementById("growth-tasks-list");
    var countLabel = document.getElementById("growth-task-count");
    if (!list) return;
    clear(list);

    var items = (data && (data.items || data.tasks)) || [];
    var total = items.length;
    var claimedCount = 0;
    var claimableCount = 0;
    var pendingCount = 0;

    var catCounts = { all: total, daily: 0, once: 0, milestone: 0 };
    items.forEach(function (t) {
      var code = t.code || t.task_code || "";
      var isClaimed = !!t.claimed || t.accept_status === "claimed";
      var isClaimable = !isClaimed && (!!t.claimable || (t.target > 0 && t.current >= t.target) || t.accept_status === "completed");
      if (isClaimed) claimedCount++;
      else if (isClaimable) claimableCount++;
      else pendingCount++;

      var periodInfo = (t.period && t.period_label) ? { period: t.period, label: t.period_label } : inferJsTaskPeriod(code);
      if (catCounts[periodInfo.period] !== undefined) {
        catCounts[periodInfo.period]++;
      }
    });

    // 动态更新分类筛选标签上的任务数量徽标
    var btnTabs = document.querySelectorAll("#growth-filter-tabs .growth-filter-btn");
    btnTabs.forEach(function (btn) {
      var f = btn.getAttribute("data-filter");
      if (f === "all") btn.textContent = "全部任务 (" + catCounts.all + ")";
      else if (f === "daily") btn.textContent = "📅 每日可刷 (" + catCounts.daily + ")";
      else if (f === "once") btn.textContent = "🎁 一次性福利 (" + catCounts.once + ")";
      else if (f === "milestone") btn.textContent = "📱 连续打卡 (" + catCounts.milestone + ")";
    });

    // 动态控制 Hero 区域「一键领取全部待领奖励」按钮
    var btnClaimAll = document.getElementById("btn-growth-claim-all");
    var btnClaimAllText = document.getElementById("btn-growth-claim-all-text");
    if (btnClaimAll) {
      if (claimableCount > 0) {
        btnClaimAll.hidden = false;
        if (btnClaimAllText) {
          btnClaimAllText.textContent = "🎁 一键领取全部待领奖励 (" + claimableCount + " 项可领)";
        }
      } else {
        btnClaimAll.hidden = true;
      }
    }

    if (items.length === 0) {
      if (countLabel) countLabel.textContent = "暂无任务";
      list.appendChild(el("div", { class: "hint", style: "grid-column:1/-1", text: "暂无成长任务数据或国内侧未登录。" }));
      return;
    }

    var filteredItems = items.filter(function (t) {
      var code = t.code || t.task_code || "";
      var isClaimed = !!t.claimed || t.accept_status === "claimed";
      if (growthHideClaimed && isClaimed) return false;
      var periodInfo = (t.period && t.period_label) ? { period: t.period, label: t.period_label } : inferJsTaskPeriod(code);
      if (growthCurrentFilter !== "all" && periodInfo.period !== growthCurrentFilter) {
        return false;
      }
      return true;
    });

    if (countLabel) {
      var filterDesc = (growthCurrentFilter === "all" ? "全部" : (growthCurrentFilter === "daily" ? "每日" : (growthCurrentFilter === "once" ? "一次性" : "连续打卡")));
      var filterNote = (filteredItems.length !== total || growthHideClaimed) ? (" (当前筛选「" + filterDesc + (growthHideClaimed ? "·隐藏已入账" : "") + "」显示 " + filteredItems.length + " 项)") : "";
      countLabel.textContent = "共 " + total + " 项 · 已入账 " + claimedCount + " 项 · 待领奖 " + claimableCount + " 项 · 待扫荡 " + pendingCount + " 项" + filterNote;
    }

    if (filteredItems.length === 0) {
      list.appendChild(el("div", {
        class: "hint",
        style: "grid-column:1/-1;padding:24px;text-align:center",
        text: "当前筛选条件下没有匹配的任务（可切换分类或取消「隐藏已入账」查看）。"
      }));
      return;
    }

    filteredItems.forEach(function (t) {
      var code = t.code || t.task_code || "";
      var name = t.name || t.title || code;
      var desc = t.desc || t.description || t.task_desc || "官方成长加速任务";
      var isClaimed = !!t.claimed || t.accept_status === "claimed";
      var isClaimable = !isClaimed && (!!t.claimable || (t.target > 0 && t.current >= t.target) || t.accept_status === "completed");
      var canAuto = (t.can_automate !== undefined) ? t.can_automate : ((t.canAutomate !== undefined) ? t.canAutomate : (code !== "donate_author"));
      var category = t.category || t.tag || "常用任务";
      var periodInfo = (t.period && t.period_label) ? { period: t.period, label: t.period_label } : inferJsTaskPeriod(code);

      var cardClass = "growth-card";
      if (isClaimed) cardClass += " done";
      else if (isClaimable) cardClass += " claimable";
      var card = el("div", { class: cardClass });

      // Header: 标题 + 周期角标 + 分类标签
      var periodBadge = el("span", {
        class: "growth-period-badge " + periodInfo.period,
        text: periodInfo.label
      });

      var titleWrap = el("div", { style: "display:flex;align-items:center;flex-wrap:wrap;gap:4px" }, [
        el("span", { class: "growth-card-title", text: name }),
        periodBadge
      ]);

      var header = el("div", { class: "growth-card-header" }, [
        titleWrap,
        el("span", { class: "growth-card-cat", text: category })
      ]);

      // Description
      var descEl = el("div", { class: "growth-card-desc", text: desc });

      // Progress bar
      var progStr = t.progress;
      if (!progStr) {
        var cur = (t.current !== undefined) ? t.current : 0;
        var tgt = (t.target !== undefined && t.target > 0) ? t.target : 1;
        progStr = cur + "/" + tgt;
      }
      var pParts = progStr.split("/");
      var curP = parseInt(pParts[0], 10) || 0;
      var maxP = parseInt(pParts[1], 10) || 1;
      var pct = Math.min(100, Math.max(0, Math.round((curP / maxP) * 100)));
      if (isClaimed) pct = 100;

      var progBox = el("div", { class: "growth-progress-box" }, [
        el("div", { class: "growth-progress-bar" }, [
          el("div", { class: "growth-progress-fill", style: "width:" + pct + "%" })
        ]),
        el("div", { class: "growth-progress-text" }, [
          el("span", { text: isClaimed ? "已达成 100%" : ("完成度 " + pct + "%") }),
          el("span", { text: progStr })
        ])
      ]);

      // Footer
      var pillClass = "growth-pill pending";
      var pillText = "待完成";
      if (isClaimed) {
        pillClass = "growth-pill claimed";
        pillText = "✓ 已入账";
      } else if (isClaimable) {
        pillClass = "growth-pill claimable";
        pillText = "🎁 待领奖";
      }

      var pill = el("span", { class: pillClass, text: pillText });

      // Reward Text
      var rewardStr = t.reward_text || t.rewardText;
      if (!rewardStr) {
        var cr = (t.reward_credit !== undefined) ? t.reward_credit : ((t.credit !== undefined) ? t.credit : 0);
        var en = (t.reward_energy !== undefined) ? t.reward_energy : ((t.energy !== undefined) ? t.energy : 0);
        if (cr > 0 && en > 0) rewardStr = "+" + cr + " 积分 · +" + en + " 能量";
        else if (cr > 0) rewardStr = "+" + cr + " 积分";
        else if (en > 0) rewardStr = "+" + en + " 能量";
        else rewardStr = "福利奖励";
      }

      // Action button
      var btnAction;
      if (isClaimed) {
        btnAction = el("button", {
          class: "ghost",
          style: "font-size:11px;padding:4px 8px;opacity:0.65",
          disabled: true,
          title: "该任务已在官方服务器结算入账，防刷机制已生效，重置周期前不会重复请求",
          text: "已完成 (防刷保护)"
        });
      } else if (isClaimable) {
        btnAction = el("button", {
          class: "primary",
          style: "font-size:11px;padding:4px 10px",
          text: "🎁 领取奖励"
        });
        btnAction.addEventListener("click", function () {
          claimDomesticTask(code, btnAction);
        });
      } else if (canAuto) {
        btnAction = el("button", { class: "ghost", style: "font-size:11px;padding:4px 8px", text: "⚡ 点亮领奖" });
        btnAction.addEventListener("click", function () {
          runDomesticTask(code, btnAction);
        });
      } else {
        var isDonateTask = (code === "donate_author");
        btnAction = el("button", { class: "ghost", style: "font-size:11px;padding:4px 8px", text: isDonateTask ? "微信支持" : "去手动完成" });
        btnAction.addEventListener("click", function () {
          if (isDonateTask) {
            alert("此项为开源微信 0.01 元捐赠打赏专属任务，需在微信小程序端真实完成。");
            return;
          }
          var jumpUrl = t.jump_url || t.jumpUrl || "";
          if (jumpUrl && /^https?:\/\//i.test(jumpUrl)) {
            window.open(jumpUrl, "_blank");
            return;
          }
          alert("此项需在官方客户端或小程序手动完成：" + desc);
        });
      }

      var footer = el("div", { class: "growth-card-footer" }, [
        el("div", { style: "display:flex;align-items:center;gap:6px" }, [
          pill,
          el("span", { class: "growth-reward-badge", text: rewardStr })
        ]),
        btnAction
      ]);

      card.appendChild(header);
      card.appendChild(descEl);
      if (category === "小程序限定" || code.indexOf("Sequential_Tasks_") === 0) {
        card.appendChild(el("div", {
          class: "hint",
          style: "color:var(--text-sub);margin:2px 0 6px 0;font-size:11px;line-height:1.4",
          text: "💡 提示：此项为微信小程序专属任务。微信搜索打开「腾讯 WorkBuddy」小程序发任意 1 句对话后，点击右下角「点亮领奖」即可秒领入账！"
        }));
      }
      card.appendChild(progBox);
      card.appendChild(footer);
      list.appendChild(card);
    });
  }

  function claimDomesticTask(taskCode, btn) {
    if (growthBusyFlag) return;
    if (btn) {
      btn.disabled = true;
      btn.textContent = "正在入账…";
    }
    growthBusy(true);

    api("/api/growth/domestic/claim", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ task_code: taskCode, code: taskCode, id: growthAcctReqId() })
    }).then(function (res) {
      var cr = res.credit_granted || 0;
      var en = res.energy_granted || 0;
      var rewardText = "";
      if (cr > 0 && en > 0) rewardText = "（+" + cr + " 积分 · +" + en + " 能量）";
      else if (cr > 0) rewardText = "（+" + cr + " 积分）";
      else if (en > 0) rewardText = "（+" + en + " 能量）";
      toast("奖励已成功入账 " + rewardText, "ok");

      if (growthLastTasks) {
        var items = growthLastTasks.items || growthLastTasks.tasks || [];
        items.forEach(function (t) {
          if (t.code === taskCode || t.task_code === taskCode) {
            t.claimed = true;
            t.claimable = false;
            t.accept_status = "claimed";
          }
        });
        renderDomesticTasks(growthLastTasks);
      }
      loadDomesticGrowth(true);
      loadDomesticGrowthAccounts(true);
    }).catch(function (e) {
      toast("领奖失败：" + e.message, "bad");
      if (btn) {
        btn.disabled = false;
        btn.textContent = "重试领取";
      }
    }).then(function () {
      growthBusy(false);
    });
  }

  function claimAllDomesticTasks() {
    if (growthBusyFlag) return;
    var btn = document.getElementById("btn-growth-claim-all");
    if (btn) {
      btn.disabled = true;
      var textEl = document.getElementById("btn-growth-claim-all-text");
      if (textEl) textEl.textContent = "正在批量领奖…";
    }
    growthBusy(true);

    api("/api/growth/domestic/claim-all", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: growthAcctReqId() })
    }).then(function (res) {
      var n = res.successCount || res.tasksCompleted || 0;
      var cr = res.totalCreditEarned || res.totalCreditGranted || 0;
      var en = res.totalEnergyEarned || res.totalEnergyGranted || 0;
      toast("全部已达成奖励已成功入账！共 " + n + " 项（+" + cr + " 积分 · +" + en + " 能量）", "ok");
      loadDomesticGrowth(false);
      loadDomesticGrowthAccounts(true);
    }).catch(function (e) {
      toast("一键领奖失败：" + e.message, "bad");
      if (btn) btn.disabled = false;
    }).then(function () {
      growthBusy(false);
    });
  }

  function runDomesticTask(taskCode, btn) {
    if (growthBusyFlag) return;
    if (btn) {
      btn.disabled = true;
      btn.textContent = "执行中…";
    }
    growthBusy(true);
    api("/api/growth/domestic/run", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ taskCode: taskCode, task_code: taskCode, code: taskCode, id: growthAcctReqId() })
    }).then(function (res) {
      var name = res.task_name || res.taskName || res.title || res.name || taskCode;
      var msg = res.message || "执行完成";
      if (res.success || res.claimed || res.skipped) {
        toast("任务「" + name + "」" + msg, "ok");

        // 乐观状态同步：如果后端确认已领奖或达成，就地更新内存状态，消除服务端微延迟造成的 0/1 闪烁
        if (growthLastTasks) {
          var items = growthLastTasks.items || growthLastTasks.tasks || [];
          items.forEach(function (it) {
            var itCode = it.code || it.task_code;
            if (itCode === taskCode) {
              if (res.claimed || res.progress_after === "claimed") {
                it.claimed = true;
                it.accept_status = "claimed";
                it.claimable = false;
              } else if (res.progress_after) {
                it.progress = res.progress_after;
              }
            }
          });
          renderDomesticTasks(growthLastTasks);
        }

        if (res.credit > 0 || res.energy > 0 || res.credit_granted > 0) {
          if (usageData) loadUsage(true, true);
        }
      } else {
        toast("执行提示：" + msg, "warn");
      }
      loadDomesticGrowth(true);
      loadDomesticGrowthAccounts(true);
    }).catch(function (e) {
      toast("执行失败：" + e.message, "bad");
      loadDomesticGrowth(false);
      loadDomesticGrowthAccounts(true);
    }).then(function () {
      growthBusy(false);
    });
  }

  function sweepDomesticGrowth() {
    if (growthBusyFlag) return;
    var consoleBox = document.getElementById("growth-sweep-console");
    var logBox = document.getElementById("growth-sweep-log");
    var statusLabel = document.getElementById("growth-sweep-status");
    var progressLabel = document.getElementById("growth-sweep-progress");

    if (consoleBox) consoleBox.hidden = false;
    if (logBox) clear(logBox);
    if (statusLabel) statusLabel.textContent = "正在按桌面/Web/小程序三端指纹全自动执行可自动化任务…";
    if (progressLabel) progressLabel.textContent = "运行中";

    var now = new Date();
    if (logBox) {
      logBox.appendChild(el("div", {
        style: "color:var(--brand);margin-bottom:4px",
        text: "[" + now.toLocaleTimeString() + "] 启动成长任务纯 API 自动化逆向流水引擎，启用 1.05s 真人节律防抖与 SSE 会话探针..."
      }));
    }

    growthBusy(true);

    api("/api/growth/domestic/sweep", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: growthAcctReqId() })
    }).then(function (res) {
      var succCount = (res.success_count !== undefined) ? res.success_count : ((res.successCount !== undefined) ? res.successCount : (res.tasks_completed || 0));
      var creditEarned = (res.total_credit_earned !== undefined) ? res.total_credit_earned : ((res.totalCreditEarned !== undefined) ? res.totalCreditEarned : (res.total_credit_granted || 0));
      var energyEarned = (res.total_energy_earned !== undefined) ? res.total_energy_earned : ((res.totalEnergyEarned !== undefined) ? res.totalEnergyEarned : (res.total_energy_granted || 0));

      var list = res.results || res.details || [];
      var manualCount = 0;
      list.forEach(function (r) {
        if (r.skipped && (r.progress_after === "manual" || /需手动完成/.test(r.message || ""))) manualCount++;
      });

      if (statusLabel) {
        if (succCount === 0 && manualCount > 0) {
          statusLabel.textContent = "一键扫荡完毕！本次无可自动完成的任务，另有 " + manualCount + " 项需手动完成（见下方日志）";
        } else if (manualCount > 0) {
          statusLabel.textContent = "一键扫荡完毕！成功执行 " + succCount + " 项，入账 " + creditEarned + " 积分；另有 " + manualCount + " 项需手动完成";
        } else {
          statusLabel.textContent = "一键扫荡完毕！成功执行 " + succCount + " 项，入账 " + creditEarned + " 积分！";
        }
      }
      if (progressLabel) progressLabel.textContent = "100%";
      if (logBox && list.length > 0) {
        list.forEach(function (r) {
          var isOk = (r.success !== undefined) ? r.success : (r.claimed || r.skipped || (r.credit_granted > 0) || (r.credit > 0));
          var sign = isOk ? "✓ " : "⚠ ";
          var color = isOk ? "var(--ok)" : "var(--warn)";
          var tCode = r.task_code || r.taskCode || r.code || "";
          var tName = r.task_name || r.taskName || r.title || r.name || tCode;
          var msg = r.message || (r.claimed ? "领取成功" : "已完成");
          var cr = (r.credit !== undefined) ? r.credit : (r.credit_granted || 0);
          var en = (r.energy !== undefined) ? r.energy : (r.energy_granted || 0);

          var detail = "[" + tCode + "] " + tName + "：" + msg;
          if (cr > 0) detail += " (入账 +" + cr + " 积分)";
          if (en > 0) detail += " (入账 +" + en + " 能量)";
          logBox.appendChild(el("div", { style: "color:" + color + ";margin:2px 0", text: sign + detail }));
        });

        var summaryTime = new Date();
        logBox.appendChild(el("div", {
          style: "color:#ebb23a;font-weight:600;margin-top:6px;border-top:1px dashed var(--g4);padding-top:4px",
          text: "[" + summaryTime.toLocaleTimeString() + "] 扫荡战报：共完成 " + succCount + " 项，累积领取 " + creditEarned + " 积分、" + energyEarned + " 能量。"
        }));
        if (res.compensation_notice) {
          logBox.appendChild(el("div", {
            style: "color:#38bdf8;font-weight:600;margin-top:3px",
            text: "🎁 " + res.compensation_notice
          }));
        }
        logBox.scrollTop = logBox.scrollHeight;
      }

      toast("扫荡完成！本次已入账 " + creditEarned + " 积分、" + energyEarned + " 能量", "ok");
      if (usageData) loadUsage(true, true);
      loadDomesticGrowth(false);
      loadDomesticGrowthAccounts(true);
    }).catch(function (e) {
      if (statusLabel) statusLabel.textContent = "扫荡中断：" + e.message;
      if (progressLabel) progressLabel.textContent = "异常";
      if (logBox) {
        logBox.appendChild(el("div", { style: "color:var(--bad);margin-top:4px", text: "× 扫荡请求异常：" + e.message }));
      }
      toast("扫荡失败：" + e.message, "bad");
      loadDomesticGrowth(false);
      loadDomesticGrowthAccounts(true);
    }).then(function () {
      growthBusy(false);
    });
  }

  function claimDomesticCompensation() {
    if (growthBusyFlag) return;
    growthBusy(true);
    api("/api/growth/domestic/compensation/claim", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: growthAcctReqId() })
    }).then(function (res) {
      toast(res.message || "官方故障补偿礼包已领取入账！", "ok");
      var banner = document.getElementById("growth-comp-banner");
      if (banner) banner.hidden = true;
      if (usageData) loadUsage(true, true);
      loadDomesticGrowth(false);
      loadDomesticGrowthAccounts(true);
    }).catch(function (e) {
      toast("领取补偿失败：" + e.message, "bad");
    }).then(function () {
      growthBusy(false);
    });
  }

  var growthCurrentBuddyData = null;
  function renderBuddyPanel(bData, tData, gData) {
    growthCurrentBuddyData = bData;
    var b = bData ? bData.buddy : null;
    var tr = bData ? bData.travel : null;

    var nameEl = document.getElementById("buddy-name");
    var rarityEl = document.getElementById("buddy-rarity");
    var descEl = document.getElementById("buddy-desc");
    var avatarEl = document.getElementById("buddy-avatar");
    var fallbackEl = document.getElementById("buddy-avatar-fallback");
    var energyEl = document.getElementById("buddy-energy-val");
    var travelEl = document.getElementById("buddy-travel-status");
    var guardianBadge = document.getElementById("growth-guardian-badge");

    if (guardianBadge) {
      if (gData && gData.running) {
        guardianBadge.style.display = "inline-block";
        var tooltip = "后台全天候守护运行中：\n- 自动收割猫猫旅行积分并重新派遣\n- 每日首次登录自动静默扫荡日常任务";
        if (gData.totalHarvests > 0) {
          tooltip += "\n- 累计已自动收割 " + gData.totalHarvests + " 次 (+" + gData.totalHarvestCredits + " 积分)";
        }
        if (gData.nextCheckAt) {
          var nextT = new Date(gData.nextCheckAt);
          tooltip += "\n- 下次自适应巡检预计：" + nextT.toLocaleTimeString();
        }
        guardianBadge.title = tooltip;
        if (gData.totalHarvestCredits > 0) {
          guardianBadge.textContent = "🟢 自动守护中 (+" + gData.totalHarvestCredits + "分)";
        } else {
          guardianBadge.textContent = "🟢 后台自动守护中";
        }
      } else {
        guardianBadge.style.display = "none";
      }
    }

    if (b) {
      if (nameEl) nameEl.textContent = b.name || "专属 Buddy";
      if (rarityEl) {
        rarityEl.textContent = b.rarity || "UR";
        rarityEl.style.display = "inline-block";
      }
      if (descEl) descEl.textContent = b.soul_desc || "清醒务实，搞钱目标感极强";
      if (avatarEl && (b.thumbnail_url || b.base_static_url)) {
        avatarEl.src = b.thumbnail_url || b.base_static_url;
        avatarEl.style.display = "block";
        if (fallbackEl) fallbackEl.style.display = "none";
      }
    } else {
      if (nameEl) nameEl.textContent = "尚未领养 Buddy";
      if (rarityEl) rarityEl.style.display = "none";
      if (descEl) descEl.textContent = "完成首领猫咪任务即可领养专属 Buddy";
    }

    var actualEnergy = (bData && bData.energy_balance !== undefined) ? bData.energy_balance : null;
    if (energyEl) {
      if (actualEnergy !== null) {
        energyEl.textContent = actualEnergy + " 能量";
        if (actualEnergy < 10) {
          energyEl.title = "开盒需 10 能量，当前差 " + (10 - actualEnergy) + " 能量（完成下方待办任务可获取）";
        } else {
          energyEl.title = "可开启 " + Math.floor(actualEnergy / 10) + " 次盲盒";
        }
      } else {
        var pendingEnergy = (tData && tData.totalEnergyPending !== undefined) ? tData.totalEnergyPending : ((tData && tData.potential_energy) || 0);
        energyEl.textContent = pendingEnergy + " 能量";
      }
    }

    if (travelEl) {
      if (!tr || tr.state === "idle") {
        travelEl.textContent = "🐾 猫咪闲置中 (可派遣出发)";
        travelEl.style.color = "#38bdf8";
        travelEl.style.background = "rgba(56,189,248,0.15)";
      } else if (tr.state === "traveling") {
        var loc = (tr.location && tr.location.name) || "咖啡馆";
        var remainMin = Math.max(0, Math.round(((tr.arrive_at || 0) - (tr.server_now || Math.floor(Date.now() / 1000))) / 60));
        travelEl.textContent = "✈️ 「" + loc + "」旅行中 (预计还剩 " + remainMin + " 分钟)";
        travelEl.style.color = "#f59e0b";
        travelEl.style.background = "rgba(245,158,11,0.15)";
      } else if (tr.state === "arrived") {
        travelEl.textContent = "🎁 已归来！信件与积分待领取";
        travelEl.style.color = "#22c55e";
        travelEl.style.background = "rgba(34,197,94,0.15)";
      }
    }
  }

  function openBuddyBlindBox(count) {
    if (growthBusyFlag) return;
    growthBusy(true);
    toast("正在开启 " + count + " 个 Buddy 盲盒…", "info");
    api("/api/growth/domestic/buddy/open", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ count: count, id: growthAcctReqId() })
    }).then(function (res) {
      toast(res.message || "盲盒开启成功！", "ok");
      loadDomesticGrowth(false);
      loadDomesticGrowthAccounts(true);
    }).catch(function (e) {
      toast("开启盲盒失败：" + e.message, "bad");
    }).then(function () {
      growthBusy(false);
    });
  }

  function travelBuddyAction(action) {
    if (growthBusyFlag) return;
    growthBusy(true);
    api("/api/growth/domestic/buddy/travel", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action: action || "auto", location_id: 1, id: growthAcctReqId() })
    }).then(function (res) {
      toast(res.message || "旅行打理完成！", "ok");
      loadDomesticGrowth(false);
      loadDomesticGrowthAccounts(true);
    }).catch(function (e) {
      toast("旅行打理异常：" + e.message, "bad");
    }).then(function () {
      growthBusy(false);
    });
  }

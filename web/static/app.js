/* Gamma-IaaS demo — клиентская логика портала (vanilla JS, без сборки). */
(function () {
  "use strict";

  function $(sel, root) { return (root || document).querySelector(sel); }
  function $all(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }

  function toast(msg) {
    var el = document.createElement("div");
    el.className = "toast";
    el.textContent = msg;
    document.body.appendChild(el);
    setTimeout(function () { el.remove(); }, 3200);
  }

  async function jsonFetch(url, opts) {
    opts = opts || {};
    opts.headers = Object.assign({ "Content-Type": "application/json" }, opts.headers || {});
    opts.credentials = "same-origin";
    var res = await fetch(url, opts);
    var data = null;
    try { data = await res.json(); } catch (e) { /* not json */ }
    if (!res.ok) {
      var msg = (data && (data.error || data.message)) || ("HTTP " + res.status);
      throw new Error(msg);
    }
    return data;
  }

  /* ---------- login ---------- */
  var loginForm = $("#login-form");
  if (loginForm) {
    async function doLogin(login, password) {
      var errBox = $("#login-error");
      if (errBox) errBox.textContent = "";
      try {
        await jsonFetch("/api/login", {
          method: "POST",
          body: JSON.stringify({ login: login, password: password })
        });
        window.location.href = "/";
      } catch (e) {
        if (errBox) errBox.textContent = e.message || "Не удалось войти";
      }
    }
    loginForm.addEventListener("submit", function (ev) {
      ev.preventDefault();
      doLogin($("#login").value.trim(), $("#password").value);
    });
    $all("[data-login]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        var login = btn.getAttribute("data-login");
        $("#login").value = login;
        $("#password").value = "demo";
        doLogin(login, "demo");
      });
    });
  }

  /* ---------- logout ---------- */
  var logoutBtn = $("#logout-btn");
  if (logoutBtn) {
    logoutBtn.addEventListener("click", async function () {
      try { await jsonFetch("/api/logout", { method: "POST" }); } catch (e) { /* ignore */ }
      window.location.href = "/login";
    });
  }

  /* ---------- onboarding tour ---------- */
  var TOUR_KEY = "gamma_tour_step";
  var TOUR_ACTIVE = "gamma_tour_active";
  var tourSteps = null;

  function tourLoad() {
    var raw = localStorage.getItem(TOUR_KEY);
    return raw ? parseInt(raw, 10) || 0 : 0;
  }
  function tourSave(idx) { localStorage.setItem(TOUR_KEY, String(idx)); }
  function tourIsActive() { return localStorage.getItem(TOUR_ACTIVE) === "1"; }
  function tourSetActive(v) {
    if (v) localStorage.setItem(TOUR_ACTIVE, "1");
    else localStorage.removeItem(TOUR_ACTIVE);
  }

  async function tourStart() {
    try {
      tourSteps = (await jsonFetch("/api/onboarding")).steps;
    } catch (e) {
      toast("Не удалось загрузить тур: " + e.message);
      return;
    }
    tourSetActive(true);
    tourSave(0);
    tourGo(0);
  }

  function tourGo(idx) {
    if (!tourSteps || idx < 0 || idx >= tourSteps.length) { tourFinish(); return; }
    var step = tourSteps[idx];
    if (step.route && step.route !== window.location.pathname) {
      tourSave(idx);
      window.location.href = step.route + "?tour=1";
      return;
    }
    tourRender(idx);
  }

  function tourCleanup() {
    tourSetActive(false);
    localStorage.removeItem(TOUR_KEY);
    var panel = $("#tour-panel");
    if (panel) panel.remove();
    $all(".tour-target").forEach(function (el) { el.classList.remove("tour-target"); });
  }

  function tourFinish() {
    tourCleanup();
    toast("Тур завершён. Приятного знакомства с порталом!");
  }

  function tourRender(idx) {
    var step = tourSteps[idx];
    $all(".tour-target").forEach(function (el) { el.classList.remove("tour-target"); });
    var target = step.target ? document.querySelector(step.target) : null;
    if (target) {
      target.classList.add("tour-target");
      target.scrollIntoView({ block: "center", behavior: "smooth" });
    }
    var panel = $("#tour-panel");
    if (!panel) {
      panel = document.createElement("div");
      panel.id = "tour-panel";
      panel.className = "tour-panel";
      document.body.appendChild(panel);
    }
    var actionHint = step.action === "click" ? "Нажмите на подсвеченный элемент" :
      step.action === "edit" ? "Попробуйте изменить значение в подсвеченном блоке" :
      step.action === "send" ? "Попробуйте отправить запрос в чат" : "";
    panel.innerHTML =
      '<div class="tour-head"><span class="tour-progress">Шаг ' + (idx + 1) + " из " + tourSteps.length + "</span>" +
      '<button class="tour-close" type="button" data-tour-skip title="Закрыть">×</button></div>' +
      "<h4>" + escapeHtml(step.title) + "</h4>" +
      "<p>" + escapeHtml(step.text) + "</p>" +
      (actionHint ? '<div class="tour-hint">' + escapeHtml(actionHint) + "</div>" : "") +
      '<div class="tour-actions">' +
      '<button class="btn btn-soft btn-sm" type="button" data-tour-skip>Пропустить</button>' +
      (idx > 0 ? '<button class="btn btn-soft btn-sm" type="button" data-tour-prev>Назад</button>' : "") +
      '<button class="btn btn-primary btn-sm" type="button" data-tour-next>' + (idx === tourSteps.length - 1 ? "Готово" : "Далее") + "</button>" +
      "</div>";
    panel.onclick = function (ev) {
      if (ev.target.closest("[data-tour-skip]")) { tourCleanup(); return; }
      if (ev.target.closest("[data-tour-prev]")) {
        var prev = Math.max(0, idx - 1);
        tourSave(prev);
        tourGo(prev);
        return;
      }
      if (ev.target.closest("[data-tour-next]")) {
        if (idx === tourSteps.length - 1) { tourFinish(); return; }
        tourSave(idx + 1);
        tourGo(idx + 1);
      }
    };
  }

  async function tourResume() {
    if (!tourIsActive()) return;
    try {
      tourSteps = (await jsonFetch("/api/onboarding")).steps;
    } catch (e) { return; }
    var idx = tourLoad();
    if (idx < 0 || idx >= tourSteps.length) { tourCleanup(); return; }
    var path = window.location.pathname;
    if (tourSteps[idx].route && tourSteps[idx].route !== path) {
      // Пользователь сам перешёл на другую страницу — подхватываем подходящий шаг.
      var found = -1;
      for (var i = idx; i < tourSteps.length; i++) {
        if (tourSteps[i].route === path) { found = i; break; }
      }
      if (found >= 0) { idx = found; tourSave(idx); }
    }
    tourRender(idx);
  }

  var tourBtn = $("#tour-btn");
  if (tourBtn) {
    tourBtn.addEventListener("click", function () { tourStart(); });
  }
  tourResume();

  /* ---------- service page: logs ---------- */
  $all("[data-pod-logs]").forEach(function (btn) {
    btn.addEventListener("click", async function () {
      var podId = btn.getAttribute("data-pod-logs");
      var box = $("#pod-logs");
      if (!box) return;
      box.hidden = false;
      box.textContent = "Загрузка логов…";
      try {
        var data = await jsonFetch("/api/pods/" + encodeURIComponent(podId) + "/logs");
        var lines = (data && data.logs) || [];
        if (!lines.length) { box.textContent = "Логов нет."; return; }
        box.innerHTML = lines.map(function (l) {
          var lv = (l.level || "info").toLowerCase();
          return '<div class="log-line"><span class="lv lv-' + escapeHtml(lv) + '">' + escapeHtml(lv.toUpperCase()) +
            '</span>' + escapeHtml(l.ts || "") + " " + escapeHtml(l.message || "") + "</div>";
        }).join("");
      } catch (e) {
        box.textContent = "Ошибка загрузки логов: " + e.message;
      }
    });
  });

  function escapeHtml(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }

  /* ---------- service page: etcd typed settings ---------- */
  var etcdRoot = $("#etcd-root");
  if (etcdRoot) {
    var etcdServiceId = etcdRoot.getAttribute("data-service-id");

    function oneOfOptions(validation) {
      if (!validation || validation.indexOf("oneof:") !== 0) return null;
      return validation.slice(6).split(",").map(function (s) { return s.trim(); }).filter(Boolean);
    }

    function etcdInput(key) {
      var list = $all("[data-etcd-input]", etcdRoot);
      for (var i = 0; i < list.length; i++) {
        if (list[i].getAttribute("data-etcd-input") === key) return list[i];
      }
      return null;
    }

    function controlFor(s) {
      var keyAttr = escapeHtml(s.key);
      var opts = oneOfOptions(s.validation);
      if (opts) {
        return '<select data-etcd-input="' + keyAttr + '">' + opts.map(function (o) {
          return '<option value="' + escapeHtml(o) + '"' + (o === s.value ? " selected" : "") + ">" + escapeHtml(o) + "</option>";
        }).join("") + "</select>";
      }
      if (s.type === "bool") {
        return '<select data-etcd-input="' + keyAttr + '">' +
          '<option value="true"' + (s.value === "true" ? " selected" : "") + ">true</option>" +
          '<option value="false"' + (s.value === "false" ? " selected" : "") + ">false</option>" +
          "</select>";
      }
      if (s.type === "json") {
        return '<textarea data-etcd-input="' + keyAttr + '">' + escapeHtml(s.value) + "</textarea>";
      }
      if (s.type === "int" || s.type === "float") {
        return '<input type="number" step="' + (s.type === "float" ? "any" : "1") + '" data-etcd-input="' + keyAttr + '" value="' + escapeHtml(s.value) + '">';
      }
      return '<input type="text" data-etcd-input="' + keyAttr + '" value="' + escapeHtml(s.value) + '">';
    }

    function renderEtcd(settings) {
      if (!settings || !settings.length) {
        etcdRoot.innerHTML = '<p class="muted small">Настроек нет.</p>';
        return;
      }
      etcdRoot.innerHTML = settings.map(function (s) {
        var typeLabel = s.type + (s.validation ? " · " + s.validation : "");
        return '<div class="etcd-row" data-etcd-key="' + escapeHtml(s.key) + '">' +
          '<div><div class="etcd-key">' + escapeHtml(s.key) + "</div>" +
          '<div class="etcd-desc">' + escapeHtml(s.description || "") +
          " · <code>" + escapeHtml(typeLabel) + "</code>" +
          (s.source === "default" ? ' · <span class="muted">по умолчанию</span>' : "") + "</div></div>" +
          '<div class="etcd-editor">' + controlFor(s) + "</div>" +
          '<div class="etcd-actions">' +
          '<button class="btn btn-soft btn-sm" type="button" data-etcd-save="' + escapeHtml(s.key) + '">Сохранить</button> ' +
          '<button class="btn btn-soft btn-sm" type="button" data-etcd-reset="' + escapeHtml(s.key) + '">Сброс</button>' +
          "</div></div>";
      }).join("");
    }

    async function loadEtcd() {
      try {
        var data = await jsonFetch("/api/services/" + encodeURIComponent(etcdServiceId) + "/etcd");
        renderEtcd(data.settings);
      } catch (e) {
        etcdRoot.innerHTML = '<p class="muted small">Не удалось загрузить etcd: ' + escapeHtml(e.message) + "</p>";
      }
    }

    etcdRoot.addEventListener("click", async function (ev) {
      var saveBtn = ev.target.closest("[data-etcd-save]");
      var resetBtn = ev.target.closest("[data-etcd-reset]");

      if (saveBtn) {
        var key = saveBtn.getAttribute("data-etcd-save");
        var input = etcdInput(key);
        if (!input) return;
        try {
          var res = await jsonFetch("/api/services/" + encodeURIComponent(etcdServiceId) + "/etcd/" + encodeURIComponent(key), {
            method: "PUT",
            body: JSON.stringify({ value: input.value })
          });
          toast("etcd: " + key + " = " + res.value);
        } catch (e) {
          toast("Ошибка etcd: " + e.message);
        }
        return;
      }

      if (resetBtn) {
        var rkey = resetBtn.getAttribute("data-etcd-reset");
        try {
          await jsonFetch("/api/services/" + encodeURIComponent(etcdServiceId) + "/etcd/" + encodeURIComponent(rkey), { method: "DELETE" });
          toast("etcd: " + rkey + " сброшен к значению по умолчанию");
          await loadEtcd();
        } catch (e) {
          toast("Ошибка etcd: " + e.message);
        }
      }
    });

    loadEtcd().then(function () {
      // Живой watch: обновляем поле при внешнем изменении ключа.
      try {
        var es = new EventSource("/api/services/" + encodeURIComponent(etcdServiceId) + "/etcd/watch");
        function onEtcdEvent(ev) {
          try {
            var data = JSON.parse(ev.data);
            var input = etcdInput(data.key);
            if (input && data.type === "put") {
              input.value = data.value;
              toast("etcd (watch): " + data.key + " = " + data.value);
            } else if (input && data.type === "delete") {
              toast("etcd (watch): " + data.key + " удалён (сброс)");
              loadEtcd();
            }
          } catch (e) { /* ignore */ }
        }
        es.addEventListener("put", onEtcdEvent);
        es.addEventListener("delete", onEtcdEvent);
      } catch (e) { /* SSE не критичен */ }
    });
  }

  /* ---------- service page: resource ordering + operations ---------- */
  var serviceIdEl = document.querySelector("#etcd-root[data-service-id]");
  var pageServiceId = serviceIdEl ? serviceIdEl.getAttribute("data-service-id") : null;

  async function waitOperation(opId, timeoutMs) {
    var deadline = Date.now() + (timeoutMs || 15000);
    var last = null;
    while (Date.now() < deadline) {
      last = await jsonFetch("/api/operations/" + encodeURIComponent(opId));
      if (last.status === "active" || last.status === "error" || last.status === "deleted") return last;
      await new Promise(function (r) { setTimeout(r, 300); });
    }
    return last;
  }

  /* ---------- order resource form ---------- */
  var orderBtn = $("#order-resource-btn");
  if (orderBtn && pageServiceId) {
    var orderFormEl = null;
    orderBtn.addEventListener("click", function () {
      if (orderFormEl) { orderFormEl.hidden = !orderFormEl.hidden; return; }
      var panel = orderBtn.closest(".panel");
      orderFormEl = document.createElement("div");
      orderFormEl.className = "order-form";
      orderFormEl.innerHTML =
        '<select id="order-type">' +
        '<option value="postgres_db">PostgreSQL БД</option>' +
        '<option value="kafka_topic">Kafka-топик</option>' +
        '<option value="redis">Redis</option>' +
        '<option value="memcached">Memcached</option>' +
        "</select>" +
        '<input id="order-name" type="text" placeholder="имя (необязательно)">' +
        '<button class="btn btn-primary btn-sm" type="button" id="order-submit">Заказать</button>' +
        '<span class="muted small" id="order-status"></span>';
      var head = panel.querySelector(".panel-head");
      if (head && head.nextSibling) panel.insertBefore(orderFormEl, head.nextSibling);
      else panel.appendChild(orderFormEl);

      orderFormEl.querySelector("#order-submit").addEventListener("click", async function () {
        var statusEl = orderFormEl.querySelector("#order-status");
        var btn = orderFormEl.querySelector("#order-submit");
        var type = orderFormEl.querySelector("#order-type").value;
        var name = orderFormEl.querySelector("#order-name").value.trim();
        btn.disabled = true;
        statusEl.textContent = "Создаю операцию…";
        try {
          var op = await jsonFetch("/api/services/" + encodeURIComponent(pageServiceId) + "/resources", {
            method: "POST",
            body: JSON.stringify({ type: type, name: name })
          });
          statusEl.textContent = "Операция " + op.id + " запущена…";
          var finalOp = await waitOperation(op.id);
          if (finalOp && finalOp.status === "active") {
            statusEl.textContent = "Готово: операция " + finalOp.id + " active";
            toast("Ресурс добавлен");
            setTimeout(function () { window.location.reload(); }, 700);
          } else if (finalOp && finalOp.status === "error") {
            statusEl.textContent = "Ошибка: " + (finalOp.error || "операция завершилась ошибкой");
            toast("Ошибка операции");
          } else {
            statusEl.textContent = "Операция в статусе: " + (finalOp ? finalOp.status : "неизвестно");
          }
        } catch (e) {
          statusEl.textContent = "Ошибка: " + e.message;
        } finally {
          btn.disabled = false;
        }
      });
    });
  }

  /* ---------- operations list for the current service ---------- */
  var opsRoot = $("#operations-root");
  if (opsRoot && pageServiceId) {
    function renderOperations(ops) {
      if (!ops.length) {
        opsRoot.innerHTML = '<p class="muted small">Операций пока нет.</p>';
        return;
      }
      opsRoot.innerHTML = ops.map(function (op) {
        var steps = (op.steps || []).map(function (st) {
          return '<span class="op-step op-step-' + escapeHtml(st.status) + '" title="' + escapeHtml(st.message || "") + '">' + escapeHtml(st.name) + "</span>";
        }).join(" → ");
        var retry = op.status === "error"
          ? ' <button class="btn btn-soft btn-sm" type="button" data-op-retry="' + escapeHtml(op.id) + '">Повторить</button>'
          : "";
        return '<div class="op-row">' +
          '<div class="op-head"><code>' + escapeHtml(op.id) + "</code> " +
          '<span class="badge status-' + escapeHtml(op.status === "active" ? "active" : op.status === "error" ? "error" : "pending") + '">' + escapeHtml(op.status) + "</span>" +
          (op.error ? ' <span class="op-error">' + escapeHtml(op.error) + "</span>" : "") +
          retry + "</div>" +
          '<div class="op-steps">' + steps + "</div>" +
          "</div>";
      }).join("");
    }

    async function loadOperations() {
      try {
        var data = await jsonFetch("/api/operations");
        var ops = (data.operations || []).filter(function (o) { return o.service_id === pageServiceId; });
        ops.sort(function (a, b) { return (b.created_at || "").localeCompare(a.created_at || ""); });
        renderOperations(ops);
      } catch (e) {
        opsRoot.innerHTML = '<p class="muted small">Не удалось загрузить операции: ' + escapeHtml(e.message) + "</p>";
      }
    }

    opsRoot.addEventListener("click", async function (ev) {
      var btn = ev.target.closest("[data-op-retry]");
      if (!btn) return;
      var opId = btn.getAttribute("data-op-retry");
      btn.disabled = true;
      try {
        var op = await jsonFetch("/api/operations/" + encodeURIComponent(opId) + "/retry", { method: "POST" });
        toast("Операция " + op.id + ": " + op.status);
        await loadOperations();
      } catch (e) {
        toast("Ошибка retry: " + e.message);
        btn.disabled = false;
      }
    });

    loadOperations();
  }

  /* ---------- AI assistant chat ---------- */
  // Универсальный чат: используется в карточке сервиса (#ai) и на главной (#catalog-ai).
  var initAIChat = function (opts) {
    var form = opts.form, logEl = opts.log, input = opts.input, root = opts.root;
    if (!form || !logEl || !input || !root) return null;

    var add = function (text, cls) {
      var d = document.createElement("div");
      d.className = "ai-msg " + cls;
      d.textContent = text;
      logEl.appendChild(d);
      logEl.scrollTop = logEl.scrollHeight;
      return d;
    };

    var send = async function (message) {
      message = (message || "").trim();
      if (!message) return;
      var groupId = opts.getGroupId ? await opts.getGroupId() : "";
      if (!groupId) {
        add("Не выбрана группа — не могу отправить запрос. Обновите страницу.", "ai-msg-bot ai-error");
        return;
      }
      add(message, "ai-msg-user");
      input.value = "";
      var thinking = add("Думаю…", "ai-msg-bot ai-thinking");
      try {
        var res = await jsonFetch("/api/ai/chat", {
          method: "POST",
          body: JSON.stringify({ group_id: groupId, message: message })
        });
        thinking.remove();
        var bot = add(res.reply || "Готово.", "ai-msg-bot");
        if (res.operation && res.operation.status === "active") bot.classList.add("ai-result");
        if (res.action === "create_service" && res.operation && res.operation.service_id) {
          var link = document.createElement("a");
          link.href = "/services/" + encodeURIComponent(res.operation.service_id);
          link.className = "btn btn-soft btn-sm";
          link.style.marginTop = "6px";
          link.textContent = "Открыть новый сервис →";
          bot.appendChild(document.createElement("br"));
          bot.appendChild(link);
          if (opts.onServiceCreated) opts.onServiceCreated(res.operation.service_id);
        }
        if (res.action === "add_resource" && res.operation && res.operation.status === "active") {
          var p = document.createElement("div");
          p.className = "muted small";
          p.style.marginTop = "6px";
          p.textContent = "Ресурсы сервиса обновятся после перезагрузки страницы.";
          bot.appendChild(p);
        }
        // Ссылка/примечание могли увеличить высоту сообщения — доскроллим лог вниз.
        logEl.scrollTop = logEl.scrollHeight;
      } catch (e) {
        thinking.remove();
        add("Ошибка: " + e.message, "ai-msg-bot ai-error");
      }
    };

    form.addEventListener("submit", function (ev) {
      ev.preventDefault();
      send(input.value);
    });
    $all("[data-ai-preset]", root).forEach(function (btn) {
      btn.addEventListener("click", function () {
        send(btn.getAttribute("data-ai-preset"));
      });
    });
    return { send: send, input: input };
  };

  // Чат в карточке сервиса: группа берётся из data-group-id.
  var aiSection = $("#ai");
  if (aiSection) {
    initAIChat({
      root: aiSection,
      form: $("#ai-form"),
      log: $("#ai-log"),
      input: $("#ai-input"),
      getGroupId: function () { return aiSection.getAttribute("data-group-id") || ""; }
    });
  }

  // Чат на главной: группа выбирается из доступных пользователю (кнопка «ИИ-помощник» / блок под шапкой).
  var catalogAI = $("#catalog-ai");
  if (catalogAI) {
    var catalogInput = $("#catalog-ai-input");
    var groupSelect = $("#catalog-ai-group");
    initAIChat({
      root: catalogAI,
      form: $("#catalog-ai-form"),
      log: $("#catalog-ai-log"),
      input: catalogInput,
      getGroupId: function () {
        if (groupSelect && groupSelect.value) return groupSelect.value;
        return catalogAI.getAttribute("data-group-id") || "";
      },
      onServiceCreated: function () {
        var hint = $("#catalog-ai-refresh");
        if (hint) hint.hidden = false;
      }
    });
    var openBtn = $("#ai-open-btn");
    if (openBtn) {
      openBtn.addEventListener("click", function () {
        catalogAI.scrollIntoView({ behavior: "smooth", block: "start" });
        if (catalogInput) catalogInput.focus();
      });
    }
    if (groupSelect) {
      jsonFetch("/api/me").then(function (me) {
        var groups = (me.groups || []).filter(function (g) { return g.can_manage; });
        if (!groups.length) {
          var none = document.createElement("option");
          none.value = "";
          none.textContent = "нет доступных групп";
          groupSelect.appendChild(none);
          groupSelect.disabled = true;
          return;
        }
        groups.forEach(function (g) {
          var opt = document.createElement("option");
          opt.value = g.id;
          opt.textContent = g.name || g.id;
          groupSelect.appendChild(opt);
        });
        groupSelect.disabled = groups.length < 2;
        catalogAI.setAttribute("data-group-id", groups[0].id);
      }).catch(function () {
        if (catalogInput) catalogInput.placeholder = "Не удалось загрузить группы — обновите страницу";
      });
    }
  }
})();

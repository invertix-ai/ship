// Ship dashboard: a dependency-free single page app that talks to /api/v1.
// All user-controlled content is rendered with textContent (via h()), never innerHTML.
(function () {
  'use strict';

  var API = '/api/v1';
  var KEY_STORAGE = 'ship_api_key';
  var app = document.getElementById('app');
  var topbar = document.getElementById('topbar');
  var me = null; // current user, from GET /me
  var unmount = null; // cleanup of the current view
  var mountSeq = 0; // increments on every navigation, lets async work detect it is stale

  // ---------- DOM helpers ----------

  // h(tag, attrs, ...children). attrs: class, text, on<event> handlers, dataset via data-*,
  // boolean props (disabled, checked, hidden...), everything else via setAttribute.
  function h(tag, attrs) {
    var el = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (k) {
        var v = attrs[k];
        if (v === undefined || v === null || v === false) return;
        if (k === 'class') el.className = v;
        else if (k === 'text') el.textContent = v;
        else if (k.slice(0, 2) === 'on' && typeof v === 'function') el.addEventListener(k.slice(2), v);
        else if (k === 'value') el.value = v;
        else if (v === true) { el.setAttribute(k, ''); if (k in el) el[k] = true; }
        else el.setAttribute(k, String(v));
      });
    }
    for (var i = 2; i < arguments.length; i++) append(el, arguments[i]);
    return el;
  }

  function append(el, child) {
    if (child === undefined || child === null || child === false) return;
    if (Array.isArray(child)) { child.forEach(function (c) { append(el, c); }); return; }
    if (typeof child === 'string' || typeof child === 'number') child = document.createTextNode(String(child));
    el.appendChild(child);
  }

  function clear(el) { while (el.firstChild) el.removeChild(el.firstChild); }

  function replace(el) {
    clear(el);
    for (var i = 1; i < arguments.length; i++) append(el, arguments[i]);
  }

  // Internal link handled by the router.
  function link(href, text, cls) { return h('a', { href: href, 'data-link': true, class: cls }, text); }

  // External link, only for http(s) URLs so a hostile value cannot become javascript:.
  function safeURL(u) { return typeof u === 'string' && /^https?:\/\//i.test(u) ? u : null; }
  function extLink(u, text) {
    var s = safeURL(u);
    if (!s) return h('span', { class: 'mono' }, u || '');
    return h('a', { href: s, target: '_blank', rel: 'noopener noreferrer', class: 'mono' }, text || s);
  }

  function mono(text) { return h('span', { class: 'mono' }, text == null ? '' : String(text)); }

  function toast(message, isError) {
    var box = document.getElementById('toast');
    var m = h('div', { class: 'msg' + (isError ? ' err' : '') }, message);
    box.appendChild(m);
    setTimeout(function () { m.remove(); }, isError ? 7000 : 3500);
  }

  function errMsg(e) {
    if (e && e.body && e.body.message) return e.body.message + (e.body.code ? ' (' + e.body.code + ')' : '');
    return (e && e.message) || String(e);
  }

  function fmtTime(v) {
    if (!v) return '';
    var d = new Date(typeof v === 'number' ? v : String(v));
    if (isNaN(d)) return String(v);
    return d.toLocaleString();
  }

  function ago(v) {
    if (!v) return h('span', { class: 'muted' }, 'never');
    var d = new Date(typeof v === 'number' ? v : String(v));
    if (isNaN(d)) return h('span', null, String(v));
    var s = Math.round((Date.now() - d.getTime()) / 1000);
    var future = s < 0;
    s = Math.abs(s);
    var txt;
    if (s < 60) txt = s + 's';
    else if (s < 3600) txt = Math.floor(s / 60) + 'm';
    else if (s < 86400) txt = Math.floor(s / 3600) + 'h';
    else txt = Math.floor(s / 86400) + 'd';
    return h('span', { title: d.toLocaleString() }, future ? 'in ' + txt : txt + ' ago');
  }

  function dollars(cost) {
    var n = cost && typeof cost.dollars === 'number' ? cost.dollars : 0;
    return '$' + (n < 1 ? n.toFixed(4) : n.toFixed(2));
  }

  var STATE_CLASS = {
    ready: 'ok', idle: 'ok', running: 'info',
    provisioning: 'warn', provisioned: 'warn', cloning: 'warn', archiving: 'warn',
    archived: '', error: 'err'
  };
  function stateBadge(state) { return h('span', { class: 'badge ' + (STATE_CLASS[state] || '') }, state || 'unknown'); }
  function isLive(state) { return state === 'ready' || state === 'idle' || state === 'running'; }

  // ---------- API ----------

  function apiKey() { try { return localStorage.getItem(KEY_STORAGE) || ''; } catch (e) { return ''; } }
  function setAPIKey(k) { try { if (k) localStorage.setItem(KEY_STORAGE, k); else localStorage.removeItem(KEY_STORAGE); } catch (e) { /* ignore */ } }

  function ApiError(status, body) {
    this.status = status;
    this.body = body || {};
    this.message = (body && body.message) || ('HTTP ' + status);
  }
  ApiError.prototype = Object.create(Error.prototype);

  function authHeaders(extra) {
    var hd = extra || {};
    var k = apiKey();
    if (k) hd['Authorization'] = 'Bearer ' + k;
    return hd;
  }

  // api(method, path, body?, opts?) resolves with the parsed JSON body or rejects with ApiError.
  // opts.noRedirect: do not jump to sign in on 401. opts.headers: extra headers.
  function api(method, path, body, opts) {
    opts = opts || {};
    var headers = authHeaders(Object.assign({ 'Accept': 'application/json' }, opts.headers || {}));
    var init = { method: method, headers: headers, credentials: 'same-origin', signal: opts.signal };
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(body);
    }
    return fetch(API + path, init).then(function (res) {
      return res.text().then(function (text) {
        var data = null;
        if (text) { try { data = JSON.parse(text); } catch (e) { data = { message: text.slice(0, 200) }; } }
        if (!res.ok || (data && data.ok === false)) {
          var err = new ApiError(res.status, data);
          if (res.status === 401 && !opts.noRedirect) handleUnauthorized();
          throw err;
        }
        return data || {};
      });
    });
  }

  function qs(params) {
    var parts = [];
    Object.keys(params).forEach(function (k) {
      if (params[k] !== undefined && params[k] !== null && params[k] !== '') parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(params[k]));
    });
    return parts.length ? '?' + parts.join('&') : '';
  }

  function enc(id) { return encodeURIComponent(id); }

  function handleUnauthorized() {
    if (apiKey()) setAPIKey('');
    me = null;
    var here = location.pathname + location.search;
    if (location.pathname !== '/signin') go('/signin' + qs({ next: here }), true);
  }

  function loadMe() {
    return api('GET', '/me', undefined, { noRedirect: true }).then(function (r) {
      me = r.user || null;
      return me;
    });
  }

  // ---------- Router ----------

  var routes = [
    { re: /^\/signin$/, view: viewSignIn, public: true },
    { re: /^\/claim$/, view: viewClaim },
    { re: /^\/(?:sandboxes)?$/, view: viewSandboxes, nav: 'sandboxes' },
    { re: /^\/sandboxes\/([^/]+)$/, view: viewSandbox, nav: 'sandboxes' },
    { re: /^\/environments$/, view: viewEnvironments, nav: 'environments' },
    { re: /^\/environments\/([^/]+)$/, view: viewEnvironment, nav: 'environments' },
    { re: /^\/api-keys$/, view: viewAPIKeys, nav: 'api-keys' },
    { re: /^\/webhooks$/, view: viewWebhooks, nav: 'webhooks' }
  ];

  function go(path, replaceState) {
    if (replaceState) history.replaceState(null, '', path);
    else history.pushState(null, '', path);
    render();
  }

  function render() {
    if (unmount) { try { unmount(); } catch (e) { /* ignore */ } unmount = null; }
    var seq = ++mountSeq;
    var path = location.pathname.replace(/\/+$/, '') || '/';
    var route = null, m = null;
    for (var i = 0; i < routes.length; i++) {
      m = path.match(routes[i].re);
      if (m) { route = routes[i]; break; }
    }
    clear(app);
    if (!route) {
      showChrome(!!me, null);
      append(app, h('div', { class: 'panel' }, h('h1', null, 'Not found'), link('/sandboxes', 'Go to sandboxes')));
      return;
    }
    var params = m.slice(1).map(decodeURIComponent);
    var ctx = { alive: function () { return seq === mountSeq; }, params: params, query: new URLSearchParams(location.search) };
    var start = route.public || me ? Promise.resolve(me) : loadMe();
    start.then(function () {
      if (!ctx.alive()) return;
      if (!route.public && !me) throw new ApiError(401, null);
      showChrome(!route.public, route.nav);
      var cleanup = route.view(app, ctx);
      if (typeof cleanup === 'function') {
        if (ctx.alive()) unmount = cleanup; else cleanup();
      }
    }).catch(function (e) {
      if (!ctx.alive()) return;
      if (e && e.status === 401) { handleUnauthorized(); return; }
      showChrome(false, null);
      append(app, h('div', { class: 'panel auth' }, h('h2', null, 'Cannot reach the Ship API'), h('p', { class: 'err-text' }, errMsg(e)),
        h('button', { onclick: function () { render(); } }, 'Retry')));
    });
  }

  function showChrome(show, nav) {
    topbar.hidden = !show;
    document.getElementById('whoami').textContent = me ? (me.login || me.displayName || me.id || '') : '';
    var links = topbar.querySelectorAll('[data-nav]');
    for (var i = 0; i < links.length; i++) links[i].classList.toggle('active', links[i].getAttribute('data-nav') === nav);
  }

  document.addEventListener('click', function (e) {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var a = e.target.closest && e.target.closest('a[data-link]');
    if (!a) return;
    e.preventDefault();
    go(a.getAttribute('href'));
  });
  window.addEventListener('popstate', render);

  document.getElementById('signout').addEventListener('click', function () {
    api('POST', '/auth/logout', {}, { noRedirect: true }).catch(function () { /* already signed out */ }).then(function () {
      setAPIKey('');
      me = null;
      go('/signin', true);
    });
  });

  // Small helper to run an action from a button: disables it while pending and toasts errors.
  function action(btn, fn) {
    btn.disabled = true;
    return Promise.resolve().then(fn).catch(function (e) { toast(errMsg(e), true); }).then(function () { btn.disabled = false; });
  }

  function secretBox(title, secret, note) {
    var copy = h('button', { class: 'small', type: 'button', onclick: function () {
      if (navigator.clipboard) navigator.clipboard.writeText(secret).then(function () { toast('Copied'); });
    } }, 'Copy');
    return h('div', { class: 'secret' }, h('div', { class: 'row between' }, h('strong', null, title), copy),
      h('code', null, secret), h('div', { class: 'muted' }, note || 'Store it now. It will not be shown again.'));
  }

  function field(labelText, input) { return h('div', { class: 'field' }, h('label', null, labelText), input); }

  // ---------- Sign in ----------

  function viewSignIn(root, ctx) {
    var next = ctx.query.get('next') || '/sandboxes';
    if (next.charAt(0) !== '/' || next.charAt(1) === '/') next = '/sandboxes'; // only same-origin paths
    var claimNote = /^\/claim/.test(next) ? h('p', { class: 'muted' }, 'Sign in to approve the agent sign-in request.') : null;
    var err = h('p', { class: 'err-text' });

    function done() { go(next, true); }

    var login = h('input', { name: 'login', autocomplete: 'username', required: true });
    var password = h('input', { name: 'password', type: 'password', autocomplete: 'current-password', required: true });
    var pwForm = h('form', { onsubmit: function (e) {
      e.preventDefault();
      err.textContent = '';
      var btn = pwForm.querySelector('button');
      btn.disabled = true;
      setAPIKey(''); // a stale key would override the new session cookie
      api('POST', '/auth/login', { login: login.value.trim(), password: password.value }, { noRedirect: true })
        .then(loadMe).then(done)
        .catch(function (e) { err.textContent = errMsg(e); })
        .then(function () { btn.disabled = false; });
    } }, field('Login', login), field('Password', password), h('button', { class: 'primary', type: 'submit' }, 'Sign in'));

    var key = h('input', { name: 'apikey', type: 'password', placeholder: 'ship_...', autocomplete: 'off', class: 'mono', required: true });
    var keyForm = h('form', { onsubmit: function (e) {
      e.preventDefault();
      err.textContent = '';
      setAPIKey(key.value.trim());
      loadMe().then(done).catch(function (e) { setAPIKey(''); err.textContent = errMsg(e); });
    } }, field('API key', key), h('button', { type: 'submit' }, 'Use API key'));

    replace(root, h('div', { class: 'auth' }, h('div', { class: 'brand' }, 'ship'),
      h('div', { class: 'panel' }, claimNote, pwForm, h('div', { class: 'or' }, 'or'), keyForm, err)));
    login.focus();
  }

  // ---------- Agent auth claim ----------

  function viewClaim(root, ctx) {
    var code = ctx.query.get('code') || '';
    var status = h('p');
    var btn = h('button', { class: 'primary', type: 'button', disabled: !code, onclick: function () {
      action(btn, function () {
        return api('POST', '/agent-auth/claim', { claimCode: code }).then(function () {
          replace(status, h('span', { class: 'badge ok' }, 'approved'), ' The agent is now signed in as ', mono(me && me.login), '. You can close this tab.');
          btn.hidden = true;
        });
      });
    } }, 'Approve sign in');
    replace(root, h('div', { class: 'auth' }, h('div', { class: 'panel' },
      h('h1', null, 'Agent sign-in request'),
      h('p', { class: 'muted' }, 'An agent asked to act as your account. Approve only if the code matches the one it shows.'),
      h('div', { class: 'field' }, h('label', null, 'Code'), h('div', { class: 'mono', style: 'font-size:22px;letter-spacing:.1em' }, code || '(missing code)')),
      btn, status)));
  }

  // ---------- Sandboxes list ----------

  var TYPES = ['small', 'default', 'large', 'xlarge'];

  function sandboxActions(sb, refresh) {
    var stop = h('button', { class: 'small', disabled: !isLive(sb.state), onclick: function () {
      action(stop, function () { return api('POST', '/sandboxes/' + enc(sb.id) + '/stop', {}).then(function () { toast('Stopping ' + sb.id); refresh(); }); });
    } }, 'Stop');
    var resume = h('button', { class: 'small', disabled: isLive(sb.state), onclick: function () {
      action(resume, function () { return api('POST', '/sandboxes/' + enc(sb.id) + '/resume', {}).then(function () { toast('Resuming ' + sb.id); refresh(); }); });
    } }, 'Resume');
    var fork = h('button', { class: 'small', onclick: function () {
      action(fork, function () {
        return api('POST', '/sandboxes/' + enc(sb.id) + '/fork', {}).then(function (r) {
          var nid = (r.sandbox && r.sandbox.id) || (r.sandboxes && r.sandboxes[0] && r.sandboxes[0].id) || '';
          toast('Forked ' + sb.id + (nid ? ' to ' + nid : ''));
          refresh();
        });
      });
    } }, 'Fork');
    var del = h('button', { class: 'small danger', onclick: function () {
      if (!confirm('Delete sandbox ' + (sb.name ? sb.name + ' ' : '') + '(' + sb.id + ')? Its data is removed permanently.')) return;
      action(del, function () {
        return api('DELETE', '/sandboxes/' + enc(sb.id), undefined, { headers: { 'X-Ship-Confirm-Delete': sb.id } })
          .then(function () { toast('Deleting ' + sb.id); refresh(true); });
      });
    } }, 'Delete');
    return [stop, resume, fork, del];
  }

  function viewSandboxes(root, ctx) {
    var cursors = [null]; // cursor of every loaded page, refreshed together
    var hasMore = false, nextCursor = null;
    var tbody = h('tbody');
    var more = h('button', { hidden: true, onclick: function () { if (nextCursor) { cursors.push(nextCursor); refresh(); } } }, 'Load more');
    var status = h('span', { class: 'muted' });
    var timer = null, inflight = false, again = false;

    function refresh() {
      if (inflight) { again = true; return; }
      inflight = true;
      again = false;
      var all = [];
      var chain = Promise.resolve();
      cursors.forEach(function (c) {
        chain = chain.then(function () {
          return api('GET', '/sandboxes' + qs({ cursor: c, limit: 50 })).then(function (r) {
            all = all.concat(r.sandboxes || []);
            var pi = r.pageInfo || {};
            hasMore = !!pi.hasMore; nextCursor = pi.nextCursor || null;
          });
        });
      });
      chain.then(function () {
        if (!ctx.alive()) return;
        renderRows(all);
        status.textContent = all.length + ' sandbox' + (all.length === 1 ? '' : 'es');
        more.hidden = !(hasMore && nextCursor);
      }).catch(function (e) {
        if (ctx.alive() && e.status !== 401) status.textContent = 'Refresh failed: ' + errMsg(e);
      }).then(function () { inflight = false; if (again && ctx.alive()) refresh(); });
    }

    function renderRows(list) {
      clear(tbody);
      if (!list.length) {
        tbody.appendChild(h('tr', null, h('td', { colspan: 7, class: 'empty' }, 'No sandboxes yet. Create one above.')));
        return;
      }
      list.forEach(function (sb) {
        tbody.appendChild(h('tr', null,
          h('td', null, link('/sandboxes/' + enc(sb.id), sb.name || '(unnamed)')),
          h('td', null, mono(sb.id)),
          h('td', null, stateBadge(sb.state), sb.health === 'degraded' ? h('span', { class: 'badge warn', title: sb.healthReason || '' }, 'degraded') : null),
          h('td', { class: 'mono' }, sb.type || ''),
          h('td', null, ago(sb.createdAt)),
          h('td', { class: 'mono' }, dollars(sb.cost)),
          h('td', { class: 'actions' }, sandboxActions(sb, refresh))));
      });
    }

    var name = h('input', { placeholder: 'optional' });
    var type = h('select', null, TYPES.map(function (t) { return h('option', { value: t, selected: t === 'default' }, t); }));
    var env = h('select', null, h('option', { value: '' }, '(account default)'));
    api('GET', '/environments').then(function (r) {
      (r.environments || []).forEach(function (e) { env.appendChild(h('option', { value: e.id }, e.name + (e.isDefault ? ' (default)' : ''))); });
    }).catch(function () { /* environment list is optional for creating */ });

    var createBtn = h('button', { class: 'primary', type: 'submit' }, 'New sandbox');
    var form = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var body = { type: type.value };
      if (name.value.trim()) body.name = name.value.trim();
      if (env.value) body.environment = env.value;
      action(createBtn, function () {
        return api('POST', '/sandboxes', body).then(function (r) {
          toast('Created ' + ((r.sandbox && r.sandbox.id) || 'sandbox'));
          name.value = '';
          refresh();
        });
      });
    } }, field('Name', name), field('Type', type), field('Environment', env), createBtn);

    replace(root,
      h('div', { class: 'row between' }, h('h1', null, 'Sandboxes'), status),
      h('div', { class: 'panel' }, form),
      h('div', { class: 'panel' }, h('table', null,
        h('thead', null, h('tr', null, ['Name', 'ID', 'State', 'Type', 'Created', 'Cost', ''].map(function (t) { return h('th', null, t); }))),
        tbody), h('div', { class: 'row', style: 'margin-top:10px' }, more)));

    refresh();
    timer = setInterval(function () { if (!document.hidden) refresh(); }, 5000);
    return function () { clearInterval(timer); };
  }

  // ---------- Sandbox detail ----------

  function viewSandbox(root, ctx) {
    var id = ctx.params[0];
    var base = '/sandboxes/' + enc(id);
    var cleanups = [];
    var sandbox = null;

    var title = h('h1', null, id);
    var actionsBox = h('div', { class: 'row' });
    var info = h('dl', { class: 'kv' });
    var portsBody = h('tbody');
    var historyBody = h('tbody');

    function loadInfo() {
      return api('GET', base).then(function (r) {
        if (!ctx.alive()) return;
        sandbox = r.sandbox || {};
        replace(title, sandbox.name || sandbox.id, ' ', stateBadge(sandbox.state));
        replace(actionsBox, sandboxActions(sandbox, function (deleted) {
          if (deleted) go('/sandboxes'); else loadInfo();
        }));
        var rows = [
          ['ID', mono(sandbox.id)],
          ['State', [stateBadge(sandbox.state), sandbox.error ? h('span', { class: 'err-text' }, ' ' + sandbox.error) : null]],
          ['Health', sandbox.health ? (sandbox.health + (sandbox.healthReason ? ': ' + sandbox.healthReason : '')) : ''],
          ['Type', mono((sandbox.type || '') + '  ' + (sandbox.vcpu || '?') + ' vCPU, ' + (sandbox.memoryGB || '?') + ' GB RAM, ' + (sandbox.diskGB || '?') + ' GB disk')],
          ['Provider', sandbox.machineProvider ? mono(sandbox.machineProvider) : null],
          ['Created', fmtTime(sandbox.createdAt)],
          ['Auto stop', sandbox.archiveAfter ? ago(sandbox.archiveAfter) : h('span', { class: 'muted' }, 'off')],
          ['IP', sandbox.ip ? mono(sandbox.ip) : null],
          ['SSH', sandbox.sshEndpoint ? mono(sandbox.sshEndpoint) : null],
          ['URL', sandbox.url ? extLink(sandbox.url) : ''],
          ['Environment', sandbox.environmentId ? mono(sandbox.environmentId) : null],
          ['Forked from', sandbox.forkedFrom ? link('/sandboxes/' + enc(sandbox.forkedFrom), sandbox.forkedFrom, 'mono') : ''],
          ['Network', sandbox.network ? mono((sandbox.network.mode || '') + ' / inbound ' + (sandbox.network.inbound || '')) : ''],
          ['Cost', mono(dollars(sandbox.cost) + (sandbox.cost && sandbox.cost.seconds ? '  (' + Math.round(sandbox.cost.seconds / 60) + ' min)' : ''))]
        ];
        clear(info);
        rows.forEach(function (r) {
          if (r[1] === '' || r[1] === null) return;
          info.appendChild(h('dt', null, r[0]));
          info.appendChild(h('dd', null, r[1]));
        });
      }).catch(function (e) {
        if (ctx.alive() && e.status === 404) replace(title, 'Sandbox not found: ', mono(id));
        else if (ctx.alive() && e.status !== 401) toast(errMsg(e), true);
      });
    }

    function loadPorts() {
      return api('GET', base + '/host').then(function (r) {
        if (!ctx.alive()) return;
        clear(portsBody);
        var ports = r.ports || [];
        if (!ports.length) { portsBody.appendChild(h('tr', null, h('td', { colspan: 4, class: 'empty' }, 'No ports exposed.'))); return; }
        ports.forEach(function (p) {
          portsBody.appendChild(h('tr', null,
            h('td', { class: 'mono' }, String(p.port)),
            h('td', null, h('span', { class: 'badge ' + (p.access === 'public' ? 'warn' : '') }, p.access || (p.isProtected ? 'private' : 'public'))),
            h('td', null, p.rawEndpoint ? mono(p.rawEndpoint) : extLink(p.url, p.baseUrl || p.url)),
            h('td', { class: 'mono muted' }, (p.protocol || 'http') + (p.title ? ' ' + p.title : ''))));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(portsBody, h('tr', null, h('td', { colspan: 4, class: 'empty' }, errMsg(e)))); });
    }

    function loadHistory() {
      return api('GET', base + '/command-history' + qs({ limit: 20 })).then(function (r) {
        if (!ctx.alive()) return;
        clear(historyBody);
        var cmds = r.commands || [];
        if (!cmds.length) { historyBody.appendChild(h('tr', null, h('td', { colspan: 4, class: 'empty' }, 'No commands yet.'))); return; }
        cmds.forEach(function (c) {
          var exit = c.exitCode == null ? '' : String(c.exitCode);
          historyBody.appendChild(h('tr', null,
            h('td', { class: 'mono' }, c.command || ''),
            h('td', null, h('span', { class: 'badge ' + (c.status === 'exited' && c.exitCode === 0 ? 'ok' : c.status === 'running' ? 'info' : c.status === 'exited' ? 'err' : 'warn') }, c.status || '')),
            h('td', { class: 'mono' }, exit),
            h('td', null, ago(c.startedAt))));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(historyBody, h('tr', null, h('td', { colspan: 4, class: 'empty' }, errMsg(e)))); });
    }

    // Expose port form.
    var portInput = h('input', { type: 'number', min: 1, max: 65535, placeholder: '3000', required: true, style: 'width:110px' });
    var publicBox = h('input', { type: 'checkbox' });
    var exposeBtn = h('button', { type: 'submit' }, 'Expose');
    var exposeForm = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var port = parseInt(portInput.value, 10);
      if (!(port > 0 && port < 65536)) { toast('Port must be 1 to 65535', true); return; }
      action(exposeBtn, function () {
        return api('POST', base + '/host', { port: port, public: publicBox.checked }).then(function () { portInput.value = ''; loadPorts(); });
      });
    } }, field('Port', portInput), h('label', { class: 'check' }, publicBox, 'Public (no token)'), exposeBtn);

    // Run command box.
    var cmdInput = h('input', { class: 'mono', placeholder: 'ls -la', style: 'flex:1;min-width:200px', required: true });
    var runBtn = h('button', { class: 'primary', type: 'submit' }, 'Run');
    var cmdOut = h('div');
    var cmdForm = h('form', { class: 'row', onsubmit: function (e) {
      e.preventDefault();
      var command = cmdInput.value;
      if (!command.trim()) return;
      replace(cmdOut, h('p', { class: 'muted' }, 'Running...'));
      action(runBtn, function () {
        return api('POST', base + '/commands', { command: command }).then(function (r) {
          if (!ctx.alive()) return;
          var exit = r.exitCode == null ? (r.signal ? 'signal ' + r.signal : 'none') : String(r.exitCode);
          replace(cmdOut,
            h('div', { class: 'row muted' }, 'exit ', h('span', { class: 'badge ' + (r.exitCode === 0 ? 'ok' : 'err') }, exit),
              r.timedOut ? h('span', { class: 'badge warn' }, 'timed out') : null,
              r.oomKilled ? h('span', { class: 'badge err' }, 'oom killed') : null),
            r.stdout ? h('pre', { class: 'out' }, r.stdout + (r.stdoutTruncated ? '\n[truncated]' : '')) : null,
            r.stderr ? h('pre', { class: 'out stderr' }, r.stderr + (r.stderrTruncated ? '\n[truncated]' : '')) : null);
          loadHistory();
        }).catch(function (e) { replace(cmdOut, h('p', { class: 'err-text' }, errMsg(e))); });
      });
    } }, cmdInput, runBtn);

    // Terminal.
    var termWrap = h('div', { class: 'term-wrap', hidden: true });
    var termBtn = h('button', { type: 'button' }, 'Open terminal');
    var termSession = null;
    termBtn.addEventListener('click', function () {
      if (termSession) { termSession.close(); termSession = null; termWrap.hidden = true; termBtn.textContent = 'Open terminal'; return; }
      termWrap.hidden = false;
      termBtn.textContent = 'Close terminal';
      termSession = openTerminal(termWrap, id, function () { termBtn.textContent = 'Reconnect'; termSession = null; });
    });
    cleanups.push(function () { if (termSession) termSession.close(); });

    // Desktop.
    var desktopBox = h('div');
    var desktopBtn = h('button', { type: 'button', onclick: function () {
      action(desktopBtn, function () {
        return api('POST', base + '/desktop', {}).then(function (r) {
          if (!ctx.alive()) return;
          var u = safeURL(r.desktopUrl);
          if (!u) { replace(desktopBox, h('p', { class: 'muted' }, r.message || (r.provisioning ? 'The desktop is starting, try again in a few seconds.' : 'No desktop URL returned.'))); return; }
          replace(desktopBox,
            h('div', { class: 'row', style: 'margin:8px 0' }, extLink(u, 'Open in new tab'), r.provisioning ? h('span', { class: 'muted' }, 'still starting, reload the frame if it is blank') : null),
            h('iframe', { class: 'desktop-frame', src: u, allow: 'clipboard-read; clipboard-write', referrerpolicy: 'no-referrer' }));
        });
      });
    } }, 'Open desktop');

    // Events.
    var eventsBox = h('div', { class: 'events' });
    var eventsStatus = h('span', { class: 'muted' }, 'connecting');
    cleanups.push(followEvents(base + '/events' + qs({ follow: 1 }), ctx, eventsBox, eventsStatus));

    replace(root,
      h('div', { class: 'row muted', style: 'margin-bottom:8px' }, link('/sandboxes', 'Sandboxes'), '/', mono(id)),
      h('div', { class: 'row between' }, title, actionsBox),
      h('div', { class: 'grid2' },
        h('div', { class: 'panel' }, h('h2', null, 'Info'), info),
        h('div', null,
          h('div', { class: 'panel' }, h('h2', null, 'Hosted ports'), h('table', null,
            h('thead', null, h('tr', null, ['Port', 'Access', 'URL', 'Protocol'].map(function (t) { return h('th', null, t); }))), portsBody),
            h('div', { style: 'margin-top:12px' }, exposeForm)),
          h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Events'), eventsStatus), eventsBox))),
      h('div', { class: 'panel' }, h('h2', null, 'Run a command'), cmdForm, cmdOut),
      h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Terminal'), termBtn), termWrap),
      h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Desktop'), desktopBtn), desktopBox),
      h('div', { class: 'panel' }, h('div', { class: 'row between' }, h('h2', null, 'Command history'),
        h('button', { class: 'small', onclick: loadHistory }, 'Refresh')),
        h('table', null, h('thead', null, h('tr', null, ['Command', 'Status', 'Exit', 'Started'].map(function (t) { return h('th', null, t); }))), historyBody)));

    loadInfo(); loadPorts(); loadHistory();
    var timer = setInterval(function () { if (!document.hidden) loadInfo(); }, 5000);
    cleanups.push(function () { clearInterval(timer); });
    return function () { cleanups.forEach(function (f) { try { f(); } catch (e) { /* ignore */ } }); };
  }

  // followEvents streams NDJSON events into box until the returned cleanup is called.
  // It reconnects with backoff when the stream ends or fails.
  function followEvents(path, ctx, box, statusEl) {
    var controller = null, stopped = false, retry = null, delay = 1000;
    var MAX = 300;
    var lastSeq = 0;

    function addEvent(ev) {
      if (ev.type === 'heartbeat') { statusEl.textContent = 'live, heartbeat ' + new Date().toLocaleTimeString(); return; }
      if (typeof ev.seq === 'number') { if (ev.seq <= lastSeq) return; lastSeq = ev.seq; }
      var stick = box.scrollTop + box.clientHeight >= box.scrollHeight - 8;
      var data = ev.data && Object.keys(ev.data).length ? JSON.stringify(ev.data) : '';
      box.appendChild(h('div', { class: 'ev' },
        h('span', { class: 't' }, ev.timestamp ? new Date(ev.timestamp).toLocaleTimeString() : ''),
        h('span', { class: 'ty' }, ev.type || 'event'), data));
      while (box.childNodes.length > MAX) box.removeChild(box.firstChild);
      if (stick) box.scrollTop = box.scrollHeight;
    }

    function connect() {
      if (stopped || !ctx.alive()) return;
      controller = new AbortController();
      statusEl.textContent = 'connecting';
      fetch(API + path, { headers: authHeaders({ 'Accept': 'application/x-ndjson' }), credentials: 'same-origin', signal: controller.signal })
        .then(function (res) {
          if (res.status === 401) { handleUnauthorized(); stopped = true; return; }
          if (!res.ok || !res.body) throw new Error('HTTP ' + res.status);
          statusEl.textContent = 'live';
          delay = 1000;
          var reader = res.body.getReader();
          var decoder = new TextDecoder();
          var buf = '';
          function pump() {
            return reader.read().then(function (chunk) {
              if (chunk.done) return;
              buf += decoder.decode(chunk.value, { stream: true });
              var lines = buf.split('\n');
              buf = lines.pop();
              lines.forEach(function (line) {
                line = line.trim();
                if (!line) return;
                try { addEvent(JSON.parse(line)); } catch (e) { /* skip malformed line */ }
              });
              return pump();
            });
          }
          return pump();
        })
        .then(function () { schedule(); }, function (e) {
          if (stopped || (e && e.name === 'AbortError')) return;
          statusEl.textContent = 'disconnected: ' + (e.message || e);
          schedule();
        });
    }

    function schedule() {
      if (stopped || !ctx.alive()) return;
      statusEl.textContent = 'reconnecting';
      retry = setTimeout(connect, delay);
      delay = Math.min(delay * 2, 15000);
    }

    connect();
    return function () { stopped = true; clearTimeout(retry); if (controller) controller.abort(); };
  }

  // ---------- Terminal ----------

  function ptyURL(id, cols, rows) {
    var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    var q = { cols: cols, rows: rows };
    var k = apiKey();
    if (k) q.access_token = k; // browsers cannot set headers on websockets
    return proto + '//' + location.host + API + '/sandboxes/' + enc(id) + '/pty' + qs(q);
  }

  // openTerminal attaches a terminal to el. Uses xterm.js when vendored, else a line terminal.
  // Returns {close}. onEnd is called when the socket closes.
  function openTerminal(el, id, onEnd) {
    clear(el);
    var encoder = new TextEncoder();
    var closed = false;
    var ws;
    function send(data) { if (ws && ws.readyState === 1) ws.send(encoder.encode(data)); }
    function sendResize(cols, rows) { if (ws && ws.readyState === 1) ws.send(JSON.stringify({ type: 'resize', cols: cols, rows: rows })); }

    if (typeof window.Terminal === 'function') {
      var term = new window.Terminal({
        cursorBlink: true, fontSize: 13, convertEol: false, scrollback: 5000,
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
        theme: { background: '#000000', foreground: '#e4e4e7' }
      });
      var fit = window.FitAddon && window.FitAddon.FitAddon ? new window.FitAddon.FitAddon() : null;
      if (fit) term.loadAddon(fit);
      term.open(el);
      if (fit) { try { fit.fit(); } catch (e) { /* not visible yet */ } }
      ws = new WebSocket(ptyURL(id, term.cols, term.rows));
      ws.binaryType = 'arraybuffer';
      ws.onopen = function () { sendResize(term.cols, term.rows); term.focus(); };
      ws.onmessage = function (m) {
        if (m.data instanceof ArrayBuffer) term.write(new Uint8Array(m.data));
        else if (!controlMessage(m.data, function (t) { term.write('\r\n\x1b[2m' + t + '\x1b[0m\r\n'); })) term.write(m.data);
      };
      ws.onclose = function (e) {
        if (!closed) term.write('\r\n\x1b[2m[disconnected' + (e.reason ? ': ' + e.reason : '') + ']\x1b[0m\r\n');
        onEnd();
      };
      var dataSub = term.onData(send);
      var binSub = term.onBinary ? term.onBinary(function (d) {
        var b = new Uint8Array(d.length);
        for (var i = 0; i < d.length; i++) b[i] = d.charCodeAt(i) & 255;
        if (ws.readyState === 1) ws.send(b);
      }) : null;
      var resizeSub = term.onResize(function (sz) { sendResize(sz.cols, sz.rows); });
      var ro = null;
      function refit() { if (fit) { try { fit.fit(); } catch (e) { /* ignore */ } } }
      if (window.ResizeObserver) { ro = new ResizeObserver(refit); ro.observe(el); }
      window.addEventListener('resize', refit);
      return { close: function () {
        closed = true;
        window.removeEventListener('resize', refit);
        if (ro) ro.disconnect();
        dataSub.dispose(); resizeSub.dispose(); if (binSub) binSub.dispose();
        try { ws.close(); } catch (e) { /* ignore */ }
        term.dispose();
        clear(el);
      } };
    }

    return openLineTerminal(el, id, onEnd);
  }

  // controlMessage handles a JSON text frame from the server (for example {"type":"exit"}).
  // Returns true when the frame was a control message.
  function controlMessage(text, show) {
    if (typeof text !== 'string' || text.charAt(0) !== '{') return false;
    try {
      var msg = JSON.parse(text);
      if (!msg || typeof msg.type !== 'string') return false;
      if (msg.type === 'exit') show('[process exited' + (msg.exitCode != null ? ' with code ' + msg.exitCode : '') + ']');
      else if (msg.type === 'error') show('[error: ' + (msg.message || msg.error || 'unknown') + ']');
      return true;
    } catch (e) { return false; }
  }

  // ANSI escape sequences (CSI, OSC, and two-byte ESC sequences) removed for the line terminal.
  var ANSI_RE = /\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[P^_][^\x1b]*\x1b\\|\x1b[@-Z\\-_]/g;
  function stripANSI(s) { return s.replace(ANSI_RE, '').replace(/\r\n/g, '\n').replace(/\r/g, '').replace(/[\x00-\x08\x0b-\x1f\x7f]/g, ''); }

  function openLineTerminal(el, id, onEnd) {
    var encoder = new TextEncoder();
    var decoder = new TextDecoder();
    var out = h('pre');
    var input = h('input', { placeholder: 'type a command and press Enter (Ctrl-C sends interrupt)', autocomplete: 'off', spellcheck: 'false' });
    var wrap = h('div', { class: 'lineterm' }, out, input);
    el.appendChild(wrap);
    var MAXLEN = 200000;
    function write(text) {
      var stick = out.scrollTop + out.clientHeight >= out.scrollHeight - 8;
      var t = out.textContent + stripANSI(text);
      if (t.length > MAXLEN) t = t.slice(t.length - MAXLEN);
      out.textContent = t;
      if (stick) out.scrollTop = out.scrollHeight;
    }
    var cols = 120, rows = 30;
    var closed = false;
    var ws = new WebSocket(ptyURL(id, cols, rows));
    ws.binaryType = 'arraybuffer';
    ws.onopen = function () { ws.send(JSON.stringify({ type: 'resize', cols: cols, rows: rows })); input.focus(); };
    ws.onmessage = function (m) {
      if (m.data instanceof ArrayBuffer) write(decoder.decode(new Uint8Array(m.data), { stream: true }));
      else if (!controlMessage(m.data, function (t) { write('\n' + t + '\n'); })) write(m.data);
    };
    ws.onclose = function (e) { if (!closed) write('\n[disconnected' + (e.reason ? ': ' + e.reason : '') + ']\n'); onEnd(); };
    input.addEventListener('keydown', function (e) {
      if (ws.readyState !== 1) return;
      if (e.key === 'Enter') { e.preventDefault(); ws.send(encoder.encode(input.value + '\r')); input.value = ''; }
      else if (e.ctrlKey && (e.key === 'c' || e.key === 'd') && !input.value) {
        e.preventDefault(); ws.send(encoder.encode(e.key === 'c' ? '\x03' : '\x04'));
      } else if (e.key === 'Tab') { e.preventDefault(); ws.send(encoder.encode(input.value + '\t')); input.value = ''; }
    });
    return { close: function () { closed = true; try { ws.close(); } catch (e) { /* ignore */ } clear(el); } };
  }

  // ---------- Environments ----------

  function viewEnvironments(root, ctx) {
    var tbody = h('tbody');
    function load() {
      return api('GET', '/environments').then(function (r) {
        if (!ctx.alive()) return;
        clear(tbody);
        var list = r.environments || [];
        if (!list.length) { tbody.appendChild(h('tr', null, h('td', { colspan: 5, class: 'empty' }, 'No environments yet.'))); return; }
        list.forEach(function (env) {
          var del = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Delete environment ' + env.name + '?')) return;
            action(del, function () { return api('DELETE', '/environments/' + enc(env.id)).then(function () { toast('Deleted ' + env.name); load(); }); });
          } }, 'Delete');
          tbody.appendChild(h('tr', null,
            h('td', null, link('/environments/' + enc(env.id), env.name || '(unnamed)'), env.isDefault ? [' ', h('span', { class: 'badge ok' }, 'default')] : null),
            h('td', null, mono(env.id)),
            h('td', { class: 'mono' }, env.latestVersionNumber ? 'v' + env.latestVersionNumber : ''),
            h('td', null, ago(env.updatedAt || env.createdAt)),
            h('td', { class: 'actions' }, h('button', { class: 'small', onclick: function () { go('/environments/' + enc(env.id)); } }, 'Edit'), del)));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(tbody, h('tr', null, h('td', { colspan: 5, class: 'empty' }, errMsg(e)))); });
    }
    var name = h('input', { placeholder: 'my-env', required: true });
    var btn = h('button', { class: 'primary', type: 'submit' }, 'Create');
    var form = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      action(btn, function () {
        return api('POST', '/environments', { name: name.value.trim() }).then(function (r) {
          name.value = '';
          var env = r.environment;
          if (env && env.id) go('/environments/' + enc(env.id)); else load();
        });
      });
    } }, field('Name', name), btn);
    replace(root, h('h1', null, 'Environments'),
      h('div', { class: 'panel' }, form),
      h('div', { class: 'panel' }, h('table', null,
        h('thead', null, h('tr', null, ['Name', 'ID', 'Version', 'Updated', ''].map(function (t) { return h('th', null, t); }))), tbody)));
    load();
  }

  function viewEnvironment(root, ctx) {
    var id = ctx.params[0];
    var name = h('input', { required: true });
    var isDefault = h('input', { type: 'checkbox' });
    var envContents = h('textarea', { placeholder: 'KEY=value\nOTHER="quoted value"', spellcheck: 'false', rows: 10 });
    var setupScript = h('textarea', { placeholder: '#!/bin/bash\napt-get install -y ...', spellcheck: 'false', rows: 10 });
    var meta = h('div', { class: 'muted' });
    var saveBtn = h('button', { class: 'primary', type: 'submit' }, 'Save');

    function fill(env) {
      name.value = env.name || '';
      isDefault.checked = !!env.isDefault;
      envContents.value = env.envContents || '';
      setupScript.value = env.setupScript || '';
      replace(meta, mono(env.id), env.latestVersionNumber ? '  version ' + env.latestVersionNumber : '', env.updatedAt ? ', updated ' + fmtTime(env.updatedAt) : '');
    }

    // GET /environments/{id}, falling back to the list when the single-item route is missing.
    api('GET', '/environments/' + enc(id)).then(function (r) { return r.environment; }).catch(function (e) {
      if (e.status === 401) throw e;
      return api('GET', '/environments').then(function (r) {
        var found = (r.environments || []).filter(function (x) { return x.id === id || x.name === id; })[0];
        if (!found) throw e;
        return found;
      });
    }).then(function (env) { if (ctx.alive() && env) fill(env); })
      .catch(function (e) { if (ctx.alive() && e.status !== 401) toast(errMsg(e), true); });

    var form = h('form', { onsubmit: function (e) {
      e.preventDefault();
      var body = { name: name.value.trim(), isDefault: isDefault.checked, envContents: envContents.value, setupScript: setupScript.value };
      action(saveBtn, function () {
        return api('PUT', '/environments/' + enc(id), body).then(function (r) {
          if (r.environment) fill(r.environment);
          toast('Saved' + (r.versionNumber ? ' as version ' + r.versionNumber : ''));
        });
      });
    } },
      field('Name', name),
      h('div', { class: 'field' }, h('label', { class: 'check' }, isDefault, 'Default environment for new sandboxes')),
      field('Environment variables (dotenv)', envContents),
      field('Setup script (runs when a sandbox starts)', setupScript),
      h('div', { class: 'row' }, saveBtn, link('/environments', 'Back')));

    replace(root,
      h('div', { class: 'row muted', style: 'margin-bottom:8px' }, link('/environments', 'Environments'), '/', mono(id)),
      h('h1', null, 'Edit environment'), h('div', { class: 'panel' }, meta, h('div', { style: 'height:12px' }), form));
  }

  // ---------- API keys ----------

  function viewAPIKeys(root, ctx) {
    var tbody = h('tbody');
    var secretSlot = h('div');
    function showSecret(title, secret) { replace(secretSlot, secret ? h('div', { class: 'panel' }, secretBox(title, secret)) : null); }

    function load() {
      return api('GET', '/api-keys').then(function (r) {
        if (!ctx.alive()) return;
        clear(tbody);
        var keys = r.apiKeys || [];
        if (!keys.length) { tbody.appendChild(h('tr', null, h('td', { colspan: 7, class: 'empty' }, 'No API keys.'))); return; }
        keys.forEach(function (k) {
          var rotate = h('button', { class: 'small', onclick: function () {
            if (!confirm('Rotate key ' + k.name + '? The old secret stops working.')) return;
            action(rotate, function () {
              return api('POST', '/api-keys/' + enc(k.id) + '/rotate', {}).then(function (r) { showSecret('New secret for ' + k.name, r.secret); load(); });
            });
          } }, 'Rotate');
          var revoke = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Revoke key ' + k.name + '? Anything using it stops working.')) return;
            action(revoke, function () { return api('DELETE', '/api-keys/' + enc(k.id)).then(function () { toast('Revoked ' + k.name); load(); }); });
          } }, 'Revoke');
          var scope = k.scope || {};
          var actions = scope.actions || [];
          tbody.appendChild(h('tr', null,
            h('td', null, k.name || '(unnamed)', k.sandboxId ? [' ', h('span', { class: 'badge', title: k.sandboxId }, 'sandbox')] : null),
            h('td', null, mono((k.keyPrefix || '') + '...' + (k.keyLastFour || ''))),
            h('td', { class: 'mono muted', title: actions.join(', ') }, actions.length ? (actions.indexOf('*') >= 0 ? 'all actions' : actions.length + ' actions') : ''),
            h('td', null, ago(k.createdAt)),
            h('td', null, ago(k.lastUsedAt)),
            h('td', null, k.expired ? h('span', { class: 'badge err' }, 'expired') : (k.expiresAt ? ago(k.expiresAt) : h('span', { class: 'muted' }, 'never'))),
            h('td', { class: 'actions' }, rotate, revoke)));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(tbody, h('tr', null, h('td', { colspan: 7, class: 'empty' }, errMsg(e)))); });
    }

    var name = h('input', { placeholder: 'ci-runner', required: true });
    var preset = h('select', null, ['full', 'ci', 'readonly', 'agent'].map(function (p) { return h('option', { value: p }, p); }));
    var ttl = h('input', { placeholder: '90d', style: 'width:90px' });
    var btn = h('button', { class: 'primary', type: 'submit' }, 'Create key');
    var form = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var body = { name: name.value.trim(), preset: preset.value };
      if (ttl.value.trim()) body.ttl = ttl.value.trim();
      action(btn, function () {
        return api('POST', '/api-keys/scoped', body).then(function (r) {
          showSecret('API key ' + body.name, r.secret);
          name.value = ''; ttl.value = '';
          load();
        });
      });
    } }, field('Name', name), field('Preset', preset), field('TTL', ttl), btn);

    replace(root, h('h1', null, 'API keys'), h('div', { class: 'panel' }, form), secretSlot,
      h('div', { class: 'panel' }, h('table', null,
        h('thead', null, h('tr', null, ['Name', 'Key', 'Scope', 'Created', 'Last used', 'Expires', ''].map(function (t) { return h('th', null, t); }))), tbody)));
    load();
  }

  // ---------- Webhooks ----------

  function viewWebhooks(root, ctx) {
    var tbody = h('tbody');
    var secretSlot = h('div');
    function showSecret(title, secret) { replace(secretSlot, secret ? h('div', { class: 'panel' }, secretBox(title, secret, 'Use it to verify webhook signatures. It will not be shown again.')) : null); }

    function load() {
      return api('GET', '/webhooks').then(function (r) {
        if (!ctx.alive()) return;
        clear(tbody);
        var list = r.webhooks || [];
        if (!list.length) { tbody.appendChild(h('tr', null, h('td', { colspan: 5, class: 'empty' }, 'No webhooks.'))); return; }
        list.forEach(function (w) {
          var rotate = h('button', { class: 'small', onclick: function () {
            if (!confirm('Rotate the signing secret of ' + w.url + '?')) return;
            action(rotate, function () { return api('POST', '/webhooks/' + enc(w.id) + '/rotate', {}).then(function (r) { showSecret('New secret for ' + w.url, r.secret); }); });
          } }, 'Rotate secret');
          var del = h('button', { class: 'small danger', onclick: function () {
            if (!confirm('Delete webhook ' + w.url + '?')) return;
            action(del, function () { return api('DELETE', '/webhooks/' + enc(w.id)).then(function () { toast('Deleted webhook'); load(); }); });
          } }, 'Delete');
          var events = w.events || [];
          tbody.appendChild(h('tr', null,
            h('td', null, w.name ? h('div', null, w.name) : null, mono(w.url)),
            h('td', null, mono(w.id)),
            h('td', { class: 'mono muted' }, events.length ? events.join(', ') : 'all events'),
            h('td', null, ago(w.createdAt)),
            h('td', { class: 'actions' }, rotate, del)));
        });
      }).catch(function (e) { if (ctx.alive() && e.status !== 401) replace(tbody, h('tr', null, h('td', { colspan: 5, class: 'empty' }, errMsg(e)))); });
    }

    var url = h('input', { type: 'url', placeholder: 'https://example.com/hooks/ship', required: true, style: 'min-width:320px' });
    var events = h('input', { placeholder: 'comma separated, empty for all', style: 'min-width:240px' });
    var btn = h('button', { class: 'primary', type: 'submit' }, 'Add webhook');
    var form = h('form', { class: 'inline-form', onsubmit: function (e) {
      e.preventDefault();
      var body = { url: url.value.trim() };
      var ev = events.value.split(/[\s,]+/).filter(Boolean);
      if (ev.length) body.events = ev;
      action(btn, function () {
        return api('POST', '/webhooks', body).then(function (r) {
          showSecret('Signing secret for ' + body.url, r.secret);
          url.value = ''; events.value = '';
          load();
        });
      });
    } }, field('URL', url), field('Events', events), btn);

    replace(root, h('h1', null, 'Webhooks'), h('div', { class: 'panel' }, form), secretSlot,
      h('div', { class: 'panel' }, h('table', null,
        h('thead', null, h('tr', null, ['Endpoint', 'ID', 'Events', 'Created', ''].map(function (t) { return h('th', null, t); }))), tbody)));
    load();
  }

  render();
})();

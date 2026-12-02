package main

// browser_embed_script.go
// 注入到内置浏览器页面的脚本（通过 CDP Page.addScriptToEvaluateOnNewDocument
// 在任何页面脚本之前执行，运行于页面主世界 main world）。
//
// 核心能力：
//   1) 独立浏览器环境适配
//   2) 游戏内「⚡ 雀魂指导助手 HUD」实时悬浮窗（展示牌效/鸣牌/防守建议与战绩账本）

const embedBotJS = `
(function () {
  'use strict';
  if (window.__qhInstalled) return;
  window.__qhInstalled = true;

  // 反检测加固
  try { Object.defineProperty(navigator, 'webdriver', { get: function () { return undefined; } }); } catch (e) {}
  try {
    if (navigator.permissions && navigator.permissions.query) {
      var origQuery = navigator.permissions.query.bind(navigator.permissions);
      navigator.permissions.query = function (p) {
        if (p && p.name === 'notifications') {
          return Promise.resolve({ state: Notification.permission });
        }
        return origQuery(p);
      };
    }
  } catch (e) {}
  try {
    if (!window.chrome) window.chrome = {};
    if (!window.chrome.runtime) window.chrome.runtime = { connect: function(){}, sendMessage: function(){} };
  } catch (e) {}
  try {
    Object.defineProperty(navigator, 'plugins', {
      get: function () { return [1, 2, 3, 4, 5]; }
    });
    Object.defineProperty(navigator, 'languages', { get: function () { return ['zh-CN', 'zh', 'en']; } });
  } catch (e) {}

  // 命令队列：Go 侧每 250ms 取走执行（仅保留本地统计清理指令）
  window.__qhCmdQueue = window.__qhCmdQueue || [];
  var qhCmdLastMap = {};
  function qhCmd(c) {
    var now = Date.now();
    var idx = c.indexOf(':');
    var key = idx > 0 ? c.slice(0, idx) : c;
    var last = qhCmdLastMap[key] || 0;
    if (now - last < 220) return;
    qhCmdLastMap[key] = now;
    window.__qhCmdQueue.push({ c: c, t: now });
  }

  var qhDomCache = {};
  function setHtmlIfChanged(el, key, html) {
    if (!el) return;
    if (qhDomCache[key] === html && el.__qhHtml === html) return;
    qhDomCache[key] = html;
    el.__qhHtml = html;
    el.innerHTML = html;
  }

  function clampPanelToViewport(d) {
    if (!d) return;
    if (!d.style.left || d.style.left === 'auto') return;
    var curL = parseFloat(d.style.left);
    var curT = parseFloat(d.style.top);
    if (isNaN(curL) || isNaN(curT)) return;
    var maxL = Math.max(0, (window.innerWidth || 1280) - 80);
    var maxT = Math.max(0, (window.innerHeight || 720) - 40);
    var cl = Math.min(Math.max(0, curL), maxL);
    var ct = Math.min(Math.max(0, curT), maxT);
    d.style.left = Math.round(cl) + 'px';
    d.style.top = Math.round(ct) + 'px';
    d.style.right = 'auto';
  }

  function escHtml(s) {
    if (!s) return '';
    return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/\x22/g, '&quot;').replace(/\x27/g, '&#39;');
  }

  function riskBadgeHtml(level, risk) {
    if (level === 'safe' || risk <= 0.01) {
      return '<span style="background:#1c3d27;color:#56d364;padding:1px 5px;border-radius:3px;font-size:10px">安</span>';
    }
    var bg = '#1f3247', fg = '#58a6ff';
    if (level === 'mid') { bg = '#423516'; fg = '#e3b341'; }
    else if (level === 'high') { bg = '#491f24'; fg = '#ff7b72'; }
    else if (level === 'extreme') { bg = '#6e1920'; fg = '#ffa198'; }
    return '<span style="background:' + bg + ';color:' + fg + ';padding:1px 5px;border-radius:3px;font-size:10px">' + risk.toFixed(0) + '%</span>';
  }

  function qhPanelHTML() {
    return '<div id="qb-hdr" style="display:flex;align-items:center;justify-content:space-between;border-bottom:1px solid rgba(255,255,255,0.12);padding-bottom:6px;margin-bottom:7px;cursor:move">' +
      '<div style="font-weight:700;font-size:13px;color:#F0F6FC">⚡ 雀魂指导助手 <span id="qb-mode-tag" style="margin-left:6px;font-size:11px;font-weight:600"><span style="background:rgba(88,166,255,0.16);color:#58A6FF;padding:2px 6px;border-radius:4px">💡 实时指导</span></span></div>' +
      '<div style="display:flex;align-items:center;gap:4px">' +
      '<button id="qb-btn-fold" title="折叠/展开面板 (Alt+Q)" style="background:transparent;color:#8B949E;border:none;cursor:pointer;font-size:13px;padding:0 4px">➖</button>' +
      '</div>' +
      '</div>' +
      '<div id="qb-round-bar" style="display:none;background:rgba(255,255,255,0.05);border-radius:5px;padding:5px 8px;margin-bottom:7px;font-size:11px;color:#C9D1D9"></div>' +
      '<div id="qb-primary-box" style="background:rgba(56,139,253,0.12);border-left:3px solid #58A6FF;border-radius:4px;padding:7px 9px;margin-bottom:7px">' +
      '<div id="qb-primary-title" style="font-size:14px;font-weight:700;color:#F0F6FC;margin-bottom:2px">等待进入对局</div>' +
      '<div id="qb-primary-sub" style="font-size:11px;color:#8B949E">在游戏内进入对局后，将实时展示何切、鸣牌与防守建议</div>' +
      '</div>' +
      '<div id="qb-hints" style="display:none;margin-bottom:7px"></div>' +
      '<div id="qb-cands-box" style="display:none;margin-bottom:7px"></div>' +
      '<div id="qb-def-box" style="display:none;margin-bottom:7px"></div>' +
      '<div id="qb-last-round" style="display:none;background:rgba(255,255,255,0.04);border-radius:4px;padding:3px 7px;margin-bottom:6px;font-size:10px;color:#A5D6FF"></div>' +
      '<div id="qb-ledger-box" style="display:none;background:rgba(22,27,34,0.96);border:1px solid #30363D;border-radius:6px;padding:7px 8px;margin-bottom:7px">' +
      '<div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:6px;border-bottom:1px solid rgba(255,255,255,0.08);padding-bottom:4px">' +
      '<div style="display:flex;gap:5px">' +
      '<button id="qb-tab-matches" style="background:#1F6FEB;color:#FFF;border:none;border-radius:4px;padding:2px 7px;cursor:pointer;font:600 10px \'Microsoft Yahei\',sans-serif">🏆 场次结算</button>' +
      '<button id="qb-tab-rounds" style="background:#21262D;color:#8B949E;border:none;border-radius:4px;padding:2px 7px;cursor:pointer;font:600 10px \'Microsoft Yahei\',sans-serif">🀄 小局得失</button>' +
      '</div>' +
      '<button id="qb-btn-clear_history" title="清空全部战绩记录与小计" style="background:rgba(248,81,73,0.15);color:#FF7B72;border:1px solid rgba(248,81,73,0.35);border-radius:4px;padding:2px 6px;cursor:pointer;font:10px \'Microsoft Yahei\',sans-serif">🗑️ 清空记录</button>' +
      '</div>' +
      '<div id="qb-ledger-list" style="max-height:155px;overflow-y:auto;font-size:10.5px"></div>' +
      '</div>' +
      '<div id="qb-sub-bar" style="display:flex;justify-content:space-between;align-items:center;background:rgba(255,255,255,0.04);border-radius:5px;padding:4px 7px;margin-bottom:5px;font-size:10.5px">' +
      '<div id="qb-sub-text" style="color:#C9D1D9;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">📊 小计: 0场 ｜ 💰+0 ｜ ⭐+0</div>' +
      '<div style="display:flex;gap:4px;margin-left:6px;flex-shrink:0">' +
      '<button id="qb-btn-ledger_toggle" title="展开/收起每局加减分与铜币明细 (Alt+H)" style="background:#21262D;color:#79C0FF;border:1px solid #30363D;border-radius:4px;padding:2px 6px;cursor:pointer;font:600 10px \'Microsoft Yahei\',sans-serif">📜 记录</button>' +
      '<button id="qb-btn-reset_sub" title="将本次小计场数/铜币/段位分归零重新计算" style="background:#21262D;color:#8B949E;border:1px solid #30363D;border-radius:4px;padding:2px 6px;cursor:pointer;font:10px \'Microsoft Yahei\',sans-serif">🧹 清零</button>' +
      '</div>' +
      '</div>' +
      '<div id="qb-footer" style="border-top:1px solid rgba(255,255,255,0.08);padding-top:5px;font-size:10px;color:#8B949E;display:flex;justify-content:space-between"></div>';
  }

  function qhMakeFab() {
    var f = document.createElement('div');
    f.id = 'qb-fab';
    f.textContent = '⚡';
    f.title = '展开雀魂指导助手 (Alt+Q)';
    f.style.cssText = 'position:fixed;top:12px;right:12px;z-index:999999;background:rgba(13,17,23,0.92);color:#58A6FF;border:1px solid #30363D;border-radius:50%;width:36px;height:36px;line-height:36px;text-align:center;cursor:pointer;font:17px sans-serif;box-shadow:0 4px 16px rgba(0,0,0,0.6);user-select:none;';
    f.addEventListener('click', function () {
      try { localStorage.setItem('qb-fold', '0'); } catch (e) {}
      f.remove();
      if (window.__qhLastStats) window.__qhStats(window.__qhLastStats);
    });
    return f;
  }

  function renderHUD(s) {
    var hud = s && s.hud;
    var rBar = document.getElementById('qb-round-bar');
    var pBox = document.getElementById('qb-primary-box');
    var pTitle = document.getElementById('qb-primary-title');
    var pSub = document.getElementById('qb-primary-sub');
    var hintsBox = document.getElementById('qb-hints');
    var candsBox = document.getElementById('qb-cands-box');
    var defBox = document.getElementById('qb-def-box');

    if (!hud || !hud.in_match) {
      if (rBar) rBar.style.display = 'none';
      if (hintsBox) hintsBox.style.display = 'none';
      if (candsBox) candsBox.style.display = 'none';
      if (defBox) defBox.style.display = 'none';
      if (pBox) { pBox.style.background = 'rgba(56,139,253,0.10)'; pBox.style.borderLeftColor = '#58A6FF'; }
      if (pTitle) pTitle.textContent = (s && s.doing) ? s.doing : '💡 纯指导待机中 — 请在游戏内手动选择场次开局';
      if (pSub) pSub.textContent = (s && s.next) ? s.next : '进入对局后将自动实时展示牌效、何切与防守安牌（纯指导模式）';
      return;
    }

    if (rBar) {
      rBar.style.display = 'block';
      var doraHtml = hud.dora_text ? (' · <span style="color:#E3B341">宝牌: ' + escHtml(hud.dora_text) + '</span>') : '';
      var shColor = hud.shanten <= 0 ? '#3FB950' : (hud.shanten === 1 ? '#58A6FF' : '#8B949E');
      setHtmlIfChanged(rBar, 'rBar', '<div style="display:flex;justify-content:space-between;align-items:center">' +
        '<span><b>' + escHtml(hud.round_text) + '</b> · 第' + hud.turn + '巡 · 余' + hud.left_tiles + '枚' + doraHtml + '</span>' +
        '<span style="background:rgba(255,255,255,0.1);color:' + shColor + ';padding:1px 6px;border-radius:4px;font-weight:700">' + escHtml(hud.shanten_text) + '</span>' +
        '</div>' +
        (hud.hand_text ? '<div style="margin-top:3px;font-family:Consolas,monospace;font-size:11px;color:#8B949E">' + escHtml(hud.hand_text) + '</div>' : ''));
    }

    if (pBox && pTitle && pSub) {
      var badge = hud.primary_badge || 'wait';
      var bg = 'rgba(56,139,253,0.12)', bd = '#58A6FF', tc = '#F0F6FC';
      if (badge === 'tsumo' || badge === 'ron') { bg = 'rgba(218,54,51,0.24)'; bd = '#F85149'; tc = '#FFA198'; }
      else if (badge === 'riichi') { bg = 'rgba(210,153,34,0.22)'; bd = '#D29922'; tc = '#FFD33D'; }
      else if (badge === 'discard') { bg = 'rgba(46,160,67,0.18)'; bd = '#3FB950'; tc = '#7EE787'; }
      else if (badge === 'meld') { bg = 'rgba(56,139,253,0.20)'; bd = '#58A6FF'; tc = '#79C0FF'; }
      else if (badge === 'pass') { bg = 'rgba(139,148,158,0.15)'; bd = '#8B949E'; tc = '#C9D1D9'; }
      pBox.style.background = bg;
      pBox.style.borderLeftColor = bd;
      pTitle.style.color = tc;
      pTitle.textContent = hud.primary_title || '';
      pSub.textContent = hud.primary_sub || '';
    }

    if (hintsBox) {
      var hints = hud.special_hints || [];
      if (hints.length > 0) {
        hintsBox.style.display = 'block';
        var hh = '';
        for (var hi = 0; hi < hints.length; hi++) {
          hh += '<div style="background:rgba(210,153,34,0.14);border:1px solid rgba(210,153,34,0.35);color:#E3B341;border-radius:4px;padding:4px 7px;font-size:11px;margin-bottom:3px">' + escHtml(hints[hi]) + '</div>';
        }
        setHtmlIfChanged(hintsBox, 'hintsBox', hh);
      } else {
        hintsBox.style.display = 'none';
      }
    }

    if (candsBox) {
      var cands = hud.candidates || [];
      if (cands.length > 0) {
        candsBox.style.display = 'block';
        var rows = '<table style="width:100%;border-collapse:collapse;font-size:11px">' +
          '<thead><tr style="color:#8B949E;border-bottom:1px solid rgba(255,255,255,0.1);text-align:left">' +
          '<th style="padding:3px 4px">候选</th>' +
          '<th style="padding:3px 4px">进张</th>' +
          '<th style="padding:3px 4px">效率/打点</th>' +
          '<th style="padding:3px 4px">风险</th>' +
          '<th style="padding:3px 4px">役/进张牌</th>' +
          '</tr></thead><tbody>';
        for (var i = 0; i < cands.length; i++) {
          var c = cands[i];
          var rowBg = c.is_best ? 'background:rgba(46,160,67,0.14);' : (i % 2 === 1 ? 'background:rgba(255,255,255,0.02);' : '');
          var actTxt = '';
          if (c.open_desc) {
            actTxt = '<span style="color:#79C0FF">' + escHtml(c.open_desc) + '</span>→<b>' + escHtml(c.tile_zh) + '</b>';
          } else {
            actTxt = (c.is_best ? '<span style="color:#3FB950">★</span> ' : '') + '<b style="color:' + (c.is_best ? '#7EE787' : '#F0F6FC') + '">' + escHtml(c.tile_zh) + '</b>';
          }
          if (c.is_dora) actTxt += ' <span style="color:#F85149;font-size:10px">宝</span>';
          if (c.backwards) actTxt += ' <span style="color:#D29922;font-size:10px">退</span>';

          var wColor = c.waits_count >= 16 ? '#FF7B72' : (c.waits_count >= 8 ? '#E3B341' : '#58A6FF');
          var waitsCell = '<b style="color:' + wColor + '">' + c.waits_count + '枚</b><span style="color:#8B949E;font-size:10px">(' + c.waits_types + '种)</span>';

          var effParts = [];
          if (c.shanten === 0) {
            effParts.push('和率' + c.agari_rate.toFixed(0) + '%');
            if (c.dama_point > 0) effParts.push('默' + c.dama_point);
            if (c.riichi_point > 0) effParts.push('立' + c.riichi_point);
          } else {
            if (c.next_waits > 0) effParts.push('进' + c.next_waits.toFixed(1));
            if (c.round_point !== 0) effParts.push((c.round_point > 0 ? '+' : '') + c.round_point);
          }

          var tags = '';
          if (c.furiten === 2) tags += '<span style="color:#F85149;font-weight:700">[振听]</span> ';
          else if (c.furiten === 1) tags += '<span style="color:#E3B341">[可振]</span> ';
          if (c.yaku_text) {
            var yc = c.yaku_text === '无役' ? '#F85149' : '#3FB950';
            tags += '<span style="color:' + yc + '">[' + escHtml(c.yaku_text) + ']</span> ';
          }
          tags += '<span style="color:#8B949E;font-family:Consolas,monospace">' + escHtml(c.waits_text) + '</span>';

          rows += '<tr style="border-bottom:1px solid rgba(255,255,255,0.05);' + rowBg + '">' +
            '<td style="padding:4px 4px;white-space:nowrap">' + actTxt + '</td>' +
            '<td style="padding:4px 4px;white-space:nowrap">' + waitsCell + '</td>' +
            '<td style="padding:4px 4px;white-space:nowrap;color:#C9D1D9">' + escHtml(effParts.join(' · ')) + '</td>' +
            '<td style="padding:4px 4px;white-space:nowrap">' + riskBadgeHtml(c.risk_level, c.risk) + '</td>' +
            '<td style="padding:4px 4px;max-width:165px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="' + escHtml(c.waits_text) + '">' + tags + '</td>' +
            '</tr>';
        }
        rows += '</tbody></table>';
        setHtmlIfChanged(candsBox, 'candsBox', rows);
      } else {
        candsBox.style.display = 'none';
      }
    }

    if (defBox) {
      var defs = hud.defenses || [];
      if (defs.length > 0) {
        defBox.style.display = 'block';
        var dh = '<div style="background:rgba(248,81,73,0.08);border:1px solid rgba(248,81,73,0.28);border-radius:5px;padding:6px 8px;font-size:11px">';
        dh += '<div style="font-weight:700;color:#FF7B72;margin-bottom:4px">🛡️ 对手威胁与手牌安牌</div>';
        for (var di = 0; di < defs.length; di++) {
          var df = defs[di];
          var stTag = df.is_riichi ? '<span style="color:#F85149;font-weight:700">⚡立直' + (df.tsumogiri_riichi ? '(摸切)' : '') + '</span>' :
            (df.meld_count + '副露 · ' + df.tenpai_rate.toFixed(0) + '%听');
          var safeStr = (df.safe_tiles && df.safe_tiles.length > 0) ?
            ('<span style="color:#56D364">现物: ' + escHtml(df.safe_tiles.join(' ')) + '</span>') :
            '<span style="color:#8B949E">无现物</span>';
          var lowStr = (df.low_risk_tiles && df.low_risk_tiles.length > 0) ?
            (' · <span style="color:#79C0FF">次安: ' + escHtml(df.low_risk_tiles.slice(0, 4).join(' ')) + '</span>') : '';
          dh += '<div style="margin-bottom:3px;line-height:1.4">' +
            '<b>' + escHtml(df.seat_name) + '(' + escHtml(df.wind_zh) + ')</b> [' + stTag + ' · ' + df.no_suji_count + '无筋] → ' +
            safeStr + lowStr + '</div>';
        }
        if ((hud.nc_safe && hud.nc_safe.length > 0) || (hud.oc_safe && hud.oc_safe.length > 0)) {
          var wallParts = [];
          if (hud.nc_safe && hud.nc_safe.length > 0) wallParts.push('NC壁安: ' + hud.nc_safe.join(' '));
          if (hud.oc_safe && hud.oc_safe.length > 0) wallParts.push('OC壁安: ' + hud.oc_safe.join(' '));
          dh += '<div style="color:#D2A8FF;font-size:10px;margin-top:2px">' + escHtml(wallParts.join(' ｜ ')) + '</div>';
        }
        dh += '</div>';
        setHtmlIfChanged(defBox, 'defBox', dh);
      } else {
        defBox.style.display = 'none';
      }
    }
  }

  window.__qhStats = function (s) {
    try {
      if (s) window.__qhLastStats = s;
      else s = window.__qhLastStats;

      var folded = false;
      try { folded = localStorage.getItem('qb-fold') === '1'; } catch (e) {}
      var d = document.getElementById('qb-panel');
      if (!d) {
        d = document.createElement('div');
        d.id = 'qb-panel';
        var savedLeft = '', savedTop = '';
        try {
          savedLeft = localStorage.getItem('qb-left') || '';
          savedTop = localStorage.getItem('qb-top') || '';
        } catch (e) {}
        var savedL = parseFloat(savedLeft), savedT = parseFloat(savedTop);
        var posCss = (isFinite(savedL) && isFinite(savedT)) ? ('left:' + Math.round(savedL) + 'px;top:' + Math.round(savedT) + 'px;') : 'top:12px;right:12px;';
        d.style.cssText = 'position:fixed;' + posCss + 'z-index:999999;background:rgba(13,17,23,0.93);backdrop-filter:blur(8px);color:#C9D1D9;border:1px solid rgba(255,255,255,0.14);padding:10px 12px;border-radius:8px;font:12px "Microsoft Yahei",sans-serif;width:415px;max-width:92vw;box-shadow:0 8px 28px rgba(0,0,0,0.65);user-select:none;';
        d.innerHTML = qhPanelHTML();
        (document.body || document.documentElement).appendChild(d);
        clampPanelToViewport(d);

        var hdr = document.getElementById('qb-hdr');
        if (hdr) {
          hdr.addEventListener('mousedown', function (e) {
            if (e.target && e.target.tagName === 'BUTTON') return;
            var sx = e.clientX, sy = e.clientY, ox = d.offsetLeft, oy = d.offsetTop;
            var moved = false;
            var move = function (ev) {
              moved = true;
              var maxL = Math.max(0, (window.innerWidth || 1280) - 80);
              var maxT = Math.max(0, (window.innerHeight || 720) - 40);
              var nl = Math.min(Math.max(0, ox + ev.clientX - sx), maxL) + 'px';
              var nt = Math.min(Math.max(0, oy + ev.clientY - sy), maxT) + 'px';
              d.style.left = nl;
              d.style.top = nt;
              d.style.right = 'auto';
            };
            var up = function () {
              document.removeEventListener('mousemove', move);
              document.removeEventListener('mouseup', up);
              if (moved) {
                try { localStorage.setItem('qb-left', d.style.left); localStorage.setItem('qb-top', d.style.top); } catch (ex) {}
              }
            };
            document.addEventListener('mousemove', move);
            document.addEventListener('mouseup', up);
          });
        }

        var bLed = document.getElementById('qb-btn-ledger_toggle');
        if (bLed) bLed.addEventListener('click', function () {
          window.__qhLedgerOpen = !window.__qhLedgerOpen;
          if (window.__qhLastStats) window.__qhStats(window.__qhLastStats);
        });
        var bResSub = document.getElementById('qb-btn-reset_sub');
        if (bResSub) bResSub.addEventListener('click', function () {
          qhCmd('reset_subtotal');
        });
        var bClrHist = document.getElementById('qb-btn-clear_history');
        if (bClrHist) bClrHist.addEventListener('click', function () {
          var now = Date.now();
          if (!bClrHist.__armUntil || now > bClrHist.__armUntil) {
            bClrHist.__armUntil = now + 3000;
            bClrHist.textContent = '⚠️ 确认清空?';
            bClrHist.style.background = 'rgba(248,81,73,0.35)';
            setTimeout(function () {
              if (bClrHist.__armUntil && Date.now() > bClrHist.__armUntil - 50) {
                bClrHist.__armUntil = 0;
                bClrHist.textContent = '🗑️ 清空记录';
                bClrHist.style.background = 'rgba(248,81,73,0.15)';
              }
            }, 3100);
            return;
          }
          bClrHist.__armUntil = 0;
          bClrHist.textContent = '🗑️ 清空记录';
          bClrHist.style.background = 'rgba(248,81,73,0.15)';
          qhCmd('clear_history');
        });
        var tMatches = document.getElementById('qb-tab-matches');
        if (tMatches) tMatches.addEventListener('click', function () {
          window.__qhLedgerTab = 'matches';
          if (window.__qhLastStats) window.__qhStats(window.__qhLastStats);
        });
        var tRounds = document.getElementById('qb-tab-rounds');
        if (tRounds) tRounds.addEventListener('click', function () {
          window.__qhLedgerTab = 'rounds';
          if (window.__qhLastStats) window.__qhStats(window.__qhLastStats);
        });

        var fb = document.getElementById('qb-btn-fold');
        if (fb) fb.addEventListener('click', function () {
          try { localStorage.setItem('qb-fold', '1'); } catch (e) {}
          d.style.display = 'none';
          if (!document.getElementById('qb-fab')) (document.body || document.documentElement).appendChild(qhMakeFab());
        });
      }

      if (folded) {
        d.style.display = 'none';
        if (!document.getElementById('qb-fab')) (document.body || document.documentElement).appendChild(qhMakeFab());
        return;
      } else {
        d.style.display = '';
        var fab = document.getElementById('qb-fab');
        if (fab) fab.remove();
      }

      if (s) {
        renderHUD(s);

        // 渲染上一小局得失点提示条
        var lrBox = document.getElementById('qb-last-round');
        if (lrBox) {
          if (s.last_round_banner) {
            lrBox.style.display = 'block';
            lrBox.textContent = '🀄 ' + s.last_round_banner;
          } else {
            lrBox.style.display = 'none';
          }
        }

        // 渲染「📊 本次小计」栏与「📜 战绩记录」抽屉
        var sub = s.subtotal || {};
        var subTxt = document.getElementById('qb-sub-text');
        if (subTxt) {
          var gp = sub.games_played || 0;
          var rks = sub.ranks || [0, 0, 0, 0];
          var gd = sub.gold_delta || 0;
          var grd = sub.grading_delta || 0;
          var sd = sub.score_delta || 0;
          var gdColor = gd > 0 ? '#E3B341' : (gd < 0 ? '#FF7B72' : '#8B949E');
          var grdColor = grd > 0 ? '#3FB950' : (grd < 0 ? '#FF7B72' : '#8B949E');
          var sdColor = sd > 0 ? '#58A6FF' : (sd < 0 ? '#FF7B72' : '#8B949E');
          var rkStr = gp > 0 ? (' <span style="color:#8B949E">(' + rks[0] + '/' + rks[1] + '/' + rks[2] + '/' + rks[3] + '位)</span>') : '';
          var rstStr = sub.reset_at ? (' <span style="color:#484F58">[' + escHtml(sub.reset_at) + '起]</span>') : '';
          setHtmlIfChanged(subTxt, 'subTxt', '<b>📊 小计 ' + gp + '场/' + (sub.rounds_played || 0) + '局</b>' + rkStr +
            ' ｜ 💰<b style="color:' + gdColor + '">' + (gd >= 0 ? '+' : '') + gd + '</b>' +
            ' ｜ ⭐<b style="color:' + grdColor + '">' + (grd >= 0 ? '+' : '') + grd + '</b>' +
            ' ｜ 🎯<span style="color:' + sdColor + '">' + (sd >= 0 ? '+' : '') + sd + '</span>' + rstStr);
        }

        var ledBox = document.getElementById('qb-ledger-box');
        var ledBtn = document.getElementById('qb-btn-ledger_toggle');
        var mLed = s.match_ledger || [];
        var rLed = s.round_ledger || [];
        if (ledBtn) {
          ledBtn.textContent = (window.__qhLedgerOpen ? '🔼 收起' : '📜 记录') + '(' + mLed.length + ')';
          ledBtn.style.borderColor = window.__qhLedgerOpen ? '#58A6FF' : '#30363D';
        }
        if (ledBox) {
          if (window.__qhLedgerOpen) {
            ledBox.style.display = 'block';
            var curTab = window.__qhLedgerTab || 'matches';
            var tmBtn = document.getElementById('qb-tab-matches');
            var trBtn = document.getElementById('qb-tab-rounds');
            if (tmBtn) {
              tmBtn.textContent = '🏆 场次结算 (' + mLed.length + ')';
              tmBtn.style.background = curTab === 'matches' ? '#1F6FEB' : '#21262D';
              tmBtn.style.color = curTab === 'matches' ? '#FFF' : '#8B949E';
            }
            if (trBtn) {
              trBtn.textContent = '🀄 小局得失 (' + rLed.length + ')';
              trBtn.style.background = curTab === 'rounds' ? '#1F6FEB' : '#21262D';
              trBtn.style.color = curTab === 'rounds' ? '#FFF' : '#8B949E';
            }
            var lList = document.getElementById('qb-ledger-list');
            if (lList) {
              if (curTab === 'matches') {
                if (mLed.length === 0) {
                  setHtmlIfChanged(lList, 'lList', '<div style="color:#8B949E;text-align:center;padding:10px 0">暂无已完成的整场结算记录</div>');
                } else {
                  var mh = '<table style="width:100%;border-collapse:collapse">';
                  for (var mi = 0; mi < mLed.length; mi++) {
                    var m = mLed[mi];
                    var rkBadge = '<span style="color:#FF7B72">4位</span>';
                    if (m.rank === 1) rkBadge = '<span style="color:#FFD33D;font-weight:700">🏆1位</span>';
                    else if (m.rank === 2) rkBadge = '<span style="color:#79C0FF;font-weight:700">🥈2位</span>';
                    else if (m.rank === 3) rkBadge = '<span style="color:#56D364">🥉3位</span>';
                    var grColor = m.grading_delta > 0 ? '#3FB950' : (m.grading_delta < 0 ? '#FF7B72' : '#8B949E');
                    var goColor = m.gold_delta > 0 ? '#E3B341' : (m.gold_delta < 0 ? '#FF7B72' : '#8B949E');
                    mh += '<tr style="border-bottom:1px solid rgba(255,255,255,0.05)">' +
                      '<td style="padding:3px 3px;color:#8B949E">' + escHtml(m.time) + '</td>' +
                      '<td style="padding:3px 3px;color:#C9D1D9">' + escHtml(m.room) + '</td>' +
                      '<td style="padding:3px 3px">' + rkBadge + '</td>' +
                      '<td style="padding:3px 3px;color:#F0F6FC">' + m.final_score + '点</td>' +
                      '<td style="padding:3px 3px;color:' + grColor + ';font-weight:600">段位' + (m.grading_delta >= 0 ? '+' : '') + m.grading_delta + '</td>' +
                      '<td style="padding:3px 3px;color:' + goColor + ';text-align:right">💰' + (m.gold_delta >= 0 ? '+' : '') + m.gold_delta + '</td>' +
                      '</tr>';
                  }
                  mh += '</table>';
                  setHtmlIfChanged(lList, 'lList', mh);
                }
              } else {
                if (rLed.length === 0) {
                  setHtmlIfChanged(lList, 'lList', '<div style="color:#8B949E;text-align:center;padding:10px 0">暂无小局得失点记录</div>');
                } else {
                  var rh = '<table style="width:100%;border-collapse:collapse">';
                  for (var ri = 0; ri < rLed.length; ri++) {
                    var r = rLed[ri];
                    var pdColor = r.point_delta > 0 ? '#3FB950' : (r.point_delta < 0 ? '#FF7B72' : '#8B949E');
                    rh += '<tr style="border-bottom:1px solid rgba(255,255,255,0.05)">' +
                      '<td style="padding:3px 3px;color:#8B949E">' + escHtml(r.time) + '</td>' +
                      '<td style="padding:3px 3px;color:#C9D1D9;font-weight:600">' + escHtml(r.round) + '</td>' +
                      '<td style="padding:3px 3px;color:#F0F6FC">' + escHtml(r.outcome) + '</td>' +
                      '<td style="padding:3px 3px;color:' + pdColor + ';font-weight:700">' + (r.point_delta >= 0 ? '+' : '') + r.point_delta + '</td>' +
                      '<td style="padding:3px 3px;color:#8B949E;text-align:right">→ ' + r.cur_score + '点</td>' +
                      '</tr>';
                  }
                  rh += '</table>';
                  setHtmlIfChanged(lList, 'lList', rh);
                }
              }
            }
          } else {
            ledBox.style.display = 'none';
          }
        }

        var ft = document.getElementById('qb-footer');
        if (ft) {
          var scoreStr = (s.score_delta >= 0 ? '+' : '') + (s.score_delta || 0);
          var gradeStr = s.grading_delta ? (' · 段位' + (s.grading_delta > 0 ? '+' : '') + s.grading_delta) : '';
          setHtmlIfChanged(ft, 'ft', '<span>累计: ' + (s.games_played || 0) + '场/' + (s.rounds_played || 0) + '局 · 和率 ' + (s.win_rate || 0).toFixed(1) + '% · 点数 ' + scoreStr + gradeStr + '</span>' +
            '<span>📡 帧 ' + (s.frames_recv || 0) + ' · <span style="color:#58A6FF">💡 实时指导</span></span>');
        }
      }
    } catch (e) {}
  };

  // 全局快捷键：Alt+H 记录；Alt+Q 折叠/展开面板
  window.addEventListener('keydown', function (ev) {
    if (!ev.altKey) return;
    var k = (ev.key || '').toLowerCase();
    var code = ev.code || '';
    if (k === 'h' || code === 'KeyH') {
      ev.preventDefault();
      window.__qhLedgerOpen = !window.__qhLedgerOpen;
      window.__qhStats(null);
    } else if (k === 'q' || code === 'KeyQ') {
      ev.preventDefault();
      var folded = false;
      try { folded = localStorage.getItem('qb-fold') === '1'; } catch (e) {}
      try { localStorage.setItem('qb-fold', folded ? '0' : '1'); } catch (e) {}
      window.__qhStats(null);
    }
  });

  window.addEventListener('resize', function () {
    clampPanelToViewport(document.getElementById('qb-panel'));
  });

  function boot() {
    window.__qhStats(null);
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', boot);
  } else {
    boot();
  }
})();
`

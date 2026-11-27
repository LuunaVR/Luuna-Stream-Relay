'use strict';
// The bitrate chart. It is drawn by time instead of by sample, so the lines glide
// to the left continuously rather than jumping once a second; the vertical scale
// steps in 0.5 Mbps and eases when it changes; lines have round joins and ends.
//
// The line is straight between the samples with each corner rounded a little, so a
// corner depends only on the two segments next to it. The window's edges only cut
// the line off (they are not points on it), and the newest part is drawn only once
// the sample after it has arrived. Together that means nothing already drawn moves.
//
// Zoom: a span of time that follows "now" (live), changed with the zoom buttons, or a
// fixed stretch cropped by dragging on the chart (the picture then stands still).
(function () {
  const HALF = 5e5; // 0.5 Mbps
  // Draw this far behind "now": the newest corner is only final once the sample
  // after it is in, and samples arrive about a second apart (plus some jitter).
  const DELAY = 2200;
  const ROUND = 0.3; // how much of each neighbouring segment a corner is rounded over (at most 0.5)

  // The spans the zoom buttons step through, in seconds.
  const SPANS = [10, 15, 30, 60, 120, 180, 300, 600, 900, 1800, 3600, 7200, 14400, 21600];
  const DEFAULT_SPAN = 60;
  const MIN_SPAN = 10;
  const MAX_SPAN = 21600; // the relay keeps six hours

  const M = (LSR.chartMath = {
    DELAY,
    SPANS,
    DEFAULT_SPAN,
    MIN_SPAN,
    MAX_SPAN,
    // The widest view: as far back as the running stream goes (never less than the
    // default span, so a stream that has only just started does not shrink the view).
    maxSpan(streamSec) { return Math.min(MAX_SPAN, Math.max(DEFAULT_SPAN, Math.floor(streamSec || 0))); },
    // The span after one press of zoom out (dir +1) or in (dir -1), within [MIN_SPAN, max].
    stepSpan(cur, dir, max) {
      if (dir > 0) {
        const next = SPANS.find((s) => s > cur);
        if (next === undefined || next > max) return Math.max(cur, Math.min(max, MAX_SPAN));
        return next;
      }
      let prev = MIN_SPAN;
      for (const s of SPANS) if (s < cur) prev = s;
      return Math.max(MIN_SPAN, Math.min(prev, cur));
    },
    // "30 s", "2 min", "1.5 h".
    spanLabel(sec) {
      const trim = (n) => String(Math.round(n * 10) / 10);
      if (sec < 120 && sec % 60 !== 0) return Math.round(sec) + ' s';
      if (sec < 3600) return trim(sec / 60) + ' min';
      return trim(sec / 3600) + ' h';
    },
    // A fixed view around a centre, kept inside [minT, maxT] and as wide as asked when it fits.
    fitView(centre, spanMs, minT, maxT) {
      const span = Math.min(spanMs, Math.max(maxT - minT, 1));
      let t0 = centre - span / 2;
      if (t0 < minT) t0 = minT;
      if (t0 + span > maxT) t0 = maxT - span;
      return { t0, t1: t0 + span };
    },
    // The time range of a drag from pixel xa to xb on a plot that maps t0..t1 to left..left+pw.
    selection(map, xa, xb) {
      const at = (x) => map.t0 + ((Math.min(Math.max(x, map.left), map.left + map.pw) - map.left) / map.pw) * (map.t1 - map.t0);
      const a = at(xa), b = at(xb);
      return { t0: Math.min(a, b), t1: Math.max(a, b) };
    },
    // The top of the scale: the biggest value rounded up to the next 0.5 Mbps (at least 2 Mbps).
    niceMax(maxBps) { return Math.max(4 * HALF, Math.ceil(maxBps / HALF) * HALF); },
    // Distance between labelled lines: 0.5, 1, 2, 5, 10 or 20 Mbps, so that there are about six.
    gridStep(maxBps) {
      for (const s of [0.5e6, 1e6, 2e6, 5e6, 10e6, 20e6]) if (maxBps / s <= 6) return s;
      return 50e6;
    },
    // The value of key at time t, between the two samples around it.
    valueAt(points, key, t) {
      if (!points.length) return 0;
      if (t <= points[0].t) return points[0][key];
      const last = points[points.length - 1];
      if (t >= last.t) return last[key];
      let lo = 0, hi = points.length - 1;
      while (hi - lo > 1) { const mid = (lo + hi) >> 1; if (points[mid].t <= t) lo = mid; else hi = mid; }
      const a = points[lo], b = points[hi];
      return a[key] + ((b[key] - a[key]) * (t - a.t)) / (b.t - a.t || 1);
    },
    // The relay's history answer as chart points.
    historyPoints(h) {
      const end = Date.parse(h.to);
      const n = h.inBps.length;
      return h.inBps.map((v, i) => ({ t: end - (n - 1 - i) * h.intervalSeconds * 1000, in: v, out: h.outBps[i] }));
    },
    // The line for one series as drawing commands in (time, value) space, covering
    // the samples that matter for [t0, tr] and a little more on each side (the
    // caller cuts it off). Each command depends only on the samples next to it, so
    // the same stretch of line always gets the same commands however the window
    // moves or whatever samples come later.
    outline(points, key, t0, tr, round = ROUND) {
      const n = points.length;
      if (!n) return [];
      let lo = 0, hi = n - 1;
      for (let i = 0; i < n; i++) if (points[i].t <= t0) lo = i; else break;
      for (let i = 0; i < n; i++) if (points[i].t >= tr) { hi = i; break; }
      lo = Math.max(0, lo - 1);
      const end = Math.min(n - 1, hi + 1);
      const P = points.slice(lo, end + 1).map((p) => ({ t: p.t, v: p[key] }));
      if (P.length === 1) return [{ op: 'M', t: P[0].t, v: P[0].v }];
      const mid = (a, b) => ({ t: (a.t + b.t) / 2, v: (a.v + b.v) / 2 });
      const toward = (a, b, f) => ({ t: a.t + (b.t - a.t) * f, v: a.v + (b.v - a.v) * f });
      const cmds = [{ op: 'M', ...(lo === 0 ? P[0] : mid(P[0], P[1])) }];
      for (let i = 1; i < P.length - 1; i++) {
        cmds.push({ op: 'L', ...toward(P[i], P[i - 1], round) });
        cmds.push({ op: 'Q', c: P[i], ...toward(P[i], P[i + 1], round) });
      }
      const last = P[P.length - 1];
      cmds.push({ op: 'L', ...(end === n - 1 ? last : mid(P[P.length - 2], last)) });
      return cmds;
    },
  });

  const PLOT = { left: 34, right: 4, top: 8, bottom: 20 };

  LSR.Chart = function Chart(canvas) {
    const self = this;
    self.canvas = canvas;
    self.points = [];
    self.spanMs = DEFAULT_SPAN * 1000; // the live window
    self.view = null;  // a fixed stretch {t0, t1} (cropped by dragging, or zoomed away from live)
    self.max = 0;      // the scale in use (eases towards the wanted one)
    self.running = false;
    self.onChange = null; // called when the view changes by dragging
    let last = 0;
    let shown = null;     // the mapping of the last picture: {t0, t1, left, pw}
    let hold = null;      // while dragging: the picture is held still
    let drag = null;      // {xa, xb}

    self.setPoints = (pts) => { self.points = pts.slice().sort((a, b) => a.t - b.t); };
    self.setSpan = (sec) => { self.spanMs = sec * 1000; };
    self.setView = (v) => { self.view = v; };
    // What the chart shows right now, as time: the fixed view, or the live window.
    self.range = (now) => {
      if (self.view) return { t0: self.view.t0, t1: self.view.t1 };
      const t1 = now - DELAY;
      return { t0: t1 - self.spanMs, t1 };
    };
    self.shown = () => shown;
    // A new live sample (about one a second).
    self.push = (t, inBps, outBps) => {
      self.points.push({ t, in: inBps, out: outBps });
      const keep = (self.view ? Math.min(self.view.t0, t - self.spanMs) : t - self.spanMs) - 60000;
      let i = 0;
      while (i < self.points.length - 2 && self.points[i + 1].t < keep) i++;
      if (i > 0) self.points.splice(0, i);
    };

    function trace(g, cmds, X, Y) {
      for (const c of cmds) {
        if (c.op === 'M') g.moveTo(X(c.t), Y(c.v));
        else if (c.op === 'L') g.lineTo(X(c.t), Y(c.v));
        else g.quadraticCurveTo(X(c.c.t), Y(c.c.v), X(c.t), Y(c.v));
      }
    }

    function clock(ms) {
      const d = new Date(ms);
      const p = (n) => String(n).padStart(2, '0');
      return p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
    }

    self.draw = function draw(now) {
      const cv = self.canvas;
      const dpr = window.devicePixelRatio || 1;
      const W = cv.clientWidth, H = cv.clientHeight;
      if (!W || !H) return;
      if (cv.width !== Math.round(W * dpr) || cv.height !== Math.round(H * dpr)) { cv.width = Math.round(W * dpr); cv.height = Math.round(H * dpr); }
      const g = cv.getContext('2d');
      g.setTransform(dpr, 0, 0, dpr, 0, 0);
      g.clearRect(0, 0, W, H);
      const { left, right, top, bottom } = PLOT;
      const pw = W - left - right, ph = H - top - bottom;
      // While dragging, the picture stands still.
      const r = hold || self.range(now);
      const t0 = r.t0, tr = r.t1, windowMs = tr - t0;
      shown = { t0, t1: tr, left, pw };

      // The scale follows the biggest value in view.
      let top2 = Math.max(M.valueAt(self.points, 'in', t0), M.valueAt(self.points, 'out', t0), M.valueAt(self.points, 'in', tr), M.valueAt(self.points, 'out', tr));
      for (const p of self.points) if (p.t > t0 && p.t < tr) top2 = Math.max(top2, p.in, p.out);
      const wanted = M.niceMax(top2);
      self.max = self.max ? self.max + (wanted - self.max) * 0.1 : wanted; // the scale glides too
      if (Math.abs(self.max - wanted) < 1e4) self.max = wanted;
      const max = self.max;
      const X = (t) => left + ((t - t0) / windowMs) * pw;
      const Y = (v) => top + ph - (v / max) * ph; // the plot area cuts off anything above

      // Rounded plot area; the lines are cut off by it, which is also what cuts them at the window's edges.
      g.save();
      g.beginPath();
      if (g.roundRect) g.roundRect(left, top, pw, ph, 10); else g.rect(left, top, pw, ph);
      g.clip();
      g.fillStyle = 'rgba(255, 255, 255, 0.02)';
      g.fillRect(left, top, pw, ph);

      // Lines every labelled step; the labels and the small 0.5 Mbps ticks sit on the left.
      const step = M.gridStep(max);
      g.strokeStyle = '#2a2a33';
      g.lineWidth = 1;
      for (let v = step; v < max; v += step) {
        const y = Math.round(Y(v)) + 0.5;
        g.beginPath(); g.moveTo(left, y); g.lineTo(left + pw, y); g.stroke();
      }
      const line = (key, color, fill) => {
        const cmds = M.outline(self.points, key, t0, tr);
        if (!cmds.length) return;
        if (fill && cmds.length > 1) {
          const grad = g.createLinearGradient(0, top, 0, top + ph);
          grad.addColorStop(0, fill); grad.addColorStop(1, 'rgba(0, 0, 0, 0)');
          g.beginPath(); trace(g, cmds, X, Y);
          g.lineTo(X(cmds[cmds.length - 1].t), top + ph); g.lineTo(X(cmds[0].t), top + ph); g.closePath();
          g.fillStyle = grad; g.fill();
        }
        g.beginPath(); trace(g, cmds, X, Y);
        g.strokeStyle = color; g.lineWidth = 2.5; g.lineJoin = 'round'; g.lineCap = 'round'; g.stroke();
      };
      line('out', '#6cc4f5', 'rgba(108, 196, 245, 0.16)');
      line('in', '#9146ff', null);
      // The stretch being selected.
      if (drag && Math.abs(drag.xb - drag.xa) > 1) {
        const xa = Math.min(drag.xa, drag.xb), xb = Math.max(drag.xa, drag.xb);
        g.fillStyle = 'rgba(145, 70, 255, 0.18)';
        g.fillRect(xa, top, xb - xa, ph);
        g.strokeStyle = 'rgba(169, 112, 255, 0.9)';
        g.lineWidth = 1;
        g.beginPath(); g.moveTo(xa + 0.5, top); g.lineTo(xa + 0.5, top + ph); g.moveTo(xb - 0.5, top); g.lineTo(xb - 0.5, top + ph); g.stroke();
      }
      g.restore();

      // Labels and ticks outside the rounded area.
      g.fillStyle = '#9a9aa8';
      g.strokeStyle = '#3a3a46';
      g.font = '10px "Segoe UI Variable", "Segoe UI", system-ui, sans-serif';
      g.textBaseline = 'middle';
      for (let v = HALF; v < max; v += HALF) {
        const y = Math.round(Y(v)) + 0.5;
        g.beginPath(); g.moveTo(left - 4, y); g.lineTo(left - 1, y); g.stroke();
      }
      g.textAlign = 'right';
      for (let v = step; v < max; v += step) g.fillText(String(v / 1e6), left - 7, Y(v));
      g.fillText('0', left - 7, Y(0) - 1);
      g.textBaseline = 'alphabetic';
      g.textAlign = 'left';
      const fixed = !!(self.view || hold);
      g.fillText(fixed ? clock(t0) : '-' + M.spanLabel(windowMs / 1000), left, H - 4);
      g.textAlign = 'right';
      g.fillText(fixed ? clock(tr) : 'now', left + pw, H - 4);
    };

    // ------------------------------------------------------------- dragging --
    // Dragging across the chart crops it to that stretch of time. The picture stops
    // moving as soon as the button goes down, and stays on the stretch afterwards
    // (until the view is reset).
    const cvX = (e) => e.clientX - self.canvas.getBoundingClientRect().left;
    function onDown(e) {
      if (e.button !== undefined && e.button !== 0) return;
      const x = cvX(e);
      if (!shown || x < PLOT.left || x > PLOT.left + shown.pw) return;
      hold = { t0: shown.t0, t1: shown.t1 };
      drag = { xa: x, xb: x };
      try { self.canvas.setPointerCapture(e.pointerId); } catch { /* no pointer to capture */ }
      e.preventDefault();
    }
    function onMove(e) { if (drag) drag.xb = cvX(e); }
    function end(commit) {
      if (!drag) return;
      const d = drag;
      drag = null;
      const base = hold;
      hold = null;
      if (!commit || Math.abs(d.xb - d.xa) < 8 || !base || !shown) return; // a click, or cancelled: carry on as before
      const sel = M.selection({ t0: base.t0, t1: base.t1, left: shown.left, pw: shown.pw }, d.xa, d.xb);
      const centre = (sel.t0 + sel.t1) / 2;
      const span = Math.max(sel.t1 - sel.t0, MIN_SPAN * 500); // at least five seconds
      self.view = M.fitView(centre, span, base.t0, base.t1);
      if (self.onChange) self.onChange(self.view);
    }
    function onUp() { end(true); }
    function onCancel() { end(false); }
    if (canvas.addEventListener) {
      canvas.addEventListener('pointerdown', onDown);
      canvas.addEventListener('pointermove', onMove);
      canvas.addEventListener('pointerup', onUp);
      canvas.addEventListener('pointercancel', onCancel);
      canvas.addEventListener('keydown', (e) => { if (e.key === 'Escape') onCancel(); });
    }
    self.dragging = () => !!drag;

    // Animation: about 30 frames a second, only while the chart can be seen.
    function loop() {
      if (!self.running) return;
      const now = Date.now();
      if (!document.hidden && cvVisible() && now - last >= 33) { last = now; self.draw(now); }
      if (document.hidden || !cvVisible()) setTimeout(loop, 400); else requestAnimationFrame(loop);
    }
    function cvVisible() { return !!self.canvas.offsetParent; }
    self.start = () => { if (!self.running) { self.running = true; loop(); } };
    self.stop = () => { self.running = false; };
  };
})();
